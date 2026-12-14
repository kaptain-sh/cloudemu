// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

// Package aws translates emulated EC2 instances and AL2023 user-data into Kubernetes Nodes.
package aws

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

const (
	DefaultEndpoint  = "http://kaptain-dev-cloudemu.kaptain-system.svc:4566"
	DefaultRegion    = "us-east-1"
	providerIDPrefix = "aws:///"
)

type ec2API interface {
	ec2.DescribeInstancesAPIClient
	DescribeInstanceTypes(context.Context, *ec2.DescribeInstanceTypesInput, ...func(*ec2.Options)) (*ec2.DescribeInstanceTypesOutput, error)
	DescribeInstanceAttribute(context.Context, *ec2.DescribeInstanceAttributeInput, ...func(*ec2.Options)) (*ec2.DescribeInstanceAttributeOutput, error)
	DescribeVolumes(context.Context, *ec2.DescribeVolumesInput, ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error)
}

type Provider struct {
	ec2                       ec2API
	cluster, region, endpoint string
	ca                        []byte
	instanceTypes             map[types.InstanceType]types.InstanceTypeInfo
}

// NewConfig deliberately uses dummy credentials and requires an explicit endpoint.
func NewConfig(endpoint, region string) (aws.Config, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil {
		return aws.Config{}, fmt.Errorf("an explicit HTTP cloudemu endpoint is required")
	}
	return aws.Config{
		Region: region, BaseEndpoint: aws.String(endpoint),
		Credentials: credentials.NewStaticCredentialsProvider("testing", "testing", ""),
		HTTPClient:  &http.Client{Timeout: 30 * time.Second},
	}, nil
}

func NewProvider(config aws.Config, cluster, endpoint string, ca []byte) *Provider {
	return &Provider{
		ec2:           ec2.NewFromConfig(config),
		cluster:       cluster,
		region:        config.Region,
		endpoint:      endpoint,
		ca:            ca,
		instanceTypes: map[types.InstanceType]types.InstanceTypeInfo{},
	}
}

func (*Provider) MatchesProviderID(id string) bool {
	return strings.HasPrefix(id, providerIDPrefix)
}

func (p *Provider) ListNodes(ctx context.Context) (map[string]*corev1.Node, error) {
	active := map[string]*corev1.Node{}
	pages := ec2.NewDescribeInstancesPaginator(p.ec2, &ec2.DescribeInstancesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("describe instances: %w", err)
		}
		for _, reservation := range page.Reservations {
			for _, instance := range reservation.Instances {
				if instance.State == nil {
					continue
				}
				state := instance.State.Name
				if state != types.InstanceStateNamePending && state != types.InstanceStateNameRunning {
					continue
				}
				id, err := providerID(instance)
				if err != nil {
					return nil, err
				}
				// Keep the ID even when user-data or capacity cannot be resolved.
				active[id] = nil
				if state == types.InstanceStateNamePending {
					continue
				}
				node, err := p.buildNode(ctx, id, instance)
				if err != nil {
					klog.ErrorS(err, "Cannot resolve emulated instance", "providerID", id)
					continue
				}
				active[id] = node
			}
		}
	}
	return active, nil
}

func (p *Provider) buildNode(ctx context.Context, id string, instance types.Instance) (*corev1.Node, error) {
	info, ok := p.instanceTypes[instance.InstanceType]
	if !ok {
		out, err := p.ec2.DescribeInstanceTypes(ctx, &ec2.DescribeInstanceTypesInput{
			InstanceTypes: []types.InstanceType{instance.InstanceType},
		})
		if err != nil {
			return nil, err
		}
		if len(out.InstanceTypes) != 1 {
			return nil, fmt.Errorf("missing instance type %s", instance.InstanceType)
		}
		info = out.InstanceTypes[0]
		p.instanceTypes[instance.InstanceType] = info
	}
	attr, err := p.ec2.DescribeInstanceAttribute(ctx, &ec2.DescribeInstanceAttributeInput{
		InstanceId: instance.InstanceId,
		Attribute:  types.InstanceAttributeNameUserData,
	})
	if err != nil {
		return nil, err
	}
	if attr.UserData == nil {
		return nil, fmt.Errorf("instance has no user-data")
	}
	cfg, err := parseNodeConfig(aws.ToString(attr.UserData.Value), p.cluster, p.endpoint, p.ca)
	if err != nil {
		return nil, err
	}
	diskGiB, err := p.rootDisk(ctx, instance)
	if err != nil {
		return nil, err
	}
	settings, err := cfg.Settings()
	if err != nil {
		return nil, err
	}
	status, err := nodeStatus(info, settings, diskGiB)
	if err != nil {
		return nil, err
	}
	name := aws.ToString(instance.PrivateDnsName)
	if name == "" || cfg.FeatureGates["InstanceIdNodeName"] {
		name = aws.ToString(instance.InstanceId)
	}
	if settings.Hostname != "" {
		name = settings.Hostname
	}
	labels := map[string]string{
		corev1.LabelHostname:           name,
		corev1.LabelArchStable:         status.NodeInfo.Architecture,
		corev1.LabelOSStable:           "linux",
		corev1.LabelInstanceTypeStable: string(instance.InstanceType),
		corev1.LabelTopologyZone:       aws.ToString(instance.Placement.AvailabilityZone),
		corev1.LabelTopologyRegion:     p.region,
	}
	for key, value := range settings.Labels {
		labels[key] = value
	}
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec:       corev1.NodeSpec{ProviderID: id, Taints: settings.RegisterWithTaints},
		Status:     status,
	}, nil
}

func (p *Provider) rootDisk(ctx context.Context, instance types.Instance) (int64, error) {
	for _, mapping := range instance.BlockDeviceMappings {
		if aws.ToString(mapping.DeviceName) != aws.ToString(instance.RootDeviceName) || mapping.Ebs == nil {
			continue
		}
		volumes, err := p.ec2.DescribeVolumes(ctx, &ec2.DescribeVolumesInput{VolumeIds: []string{aws.ToString(mapping.Ebs.VolumeId)}})
		if err != nil {
			return 0, err
		}
		if len(volumes.Volumes) != 1 || aws.ToInt32(volumes.Volumes[0].Size) <= 0 {
			return 0, fmt.Errorf("root volume has no size")
		}
		return int64(aws.ToInt32(volumes.Volumes[0].Size)), nil
	}
	return 0, fmt.Errorf("instance has no root EBS volume mapping")
}

func providerID(instance types.Instance) (string, error) {
	if instance.Placement == nil || aws.ToString(instance.Placement.AvailabilityZone) == "" || aws.ToString(instance.InstanceId) == "" {
		return "", fmt.Errorf("instance ID or availability zone is missing")
	}
	return providerIDPrefix + aws.ToString(instance.Placement.AvailabilityZone) + "/" + aws.ToString(instance.InstanceId), nil
}
