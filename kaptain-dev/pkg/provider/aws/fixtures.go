// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package aws

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/smithy-go"
	"sigs.k8s.io/yaml"
)

const (
	discoveryTag     = "kaptain.sh/discovery"
	assumeRolePolicy = `{"Version":"2012-10-17","Statement":[{
        "Effect":"Allow",
        "Principal":{"Service":["ec2.amazonaws.com","eks.amazonaws.com"]},
        "Action":"sts:AssumeRole"
    }]}`
)

type FixtureConfig struct {
	VPCCIDR           string `json:"vpcCIDR"`
	SubnetCIDR        string `json:"subnetCIDR"`
	RootVolumeSizeGiB int32  `json:"rootVolumeSizeGiB"`
	EKSVersion        string `json:"eksVersion"`
}

type FixtureResources struct {
	ClusterName     string `json:"clusterName"`
	Region          string `json:"region"`
	SubnetID        string `json:"subnetId"`
	SecurityGroupID string `json:"securityGroupId"`
	AMIID           string `json:"amiId"`
	InstanceProfile string `json:"instanceProfile"`
	RoleARN         string `json:"roleArn"`
	ClusterEndpoint string `json:"clusterEndpoint"`
	ClusterCA       string `json:"clusterCA"`
	ServiceCIDR     string `json:"serviceCIDR"`
}

// Files returns the fixture data consumed by the lab and its Kind test.
func (r *FixtureResources) Files() (map[string]string, error) {
	encoded, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	bootstrap, err := yaml.Marshal(map[string]any{
		"apiVersion": "node.eks.aws/v1alpha1",
		"kind":       "NodeConfig",
		"spec": map[string]any{
			"cluster": map[string]string{
				"name":                 r.ClusterName,
				"apiServerEndpoint":    r.ClusterEndpoint,
				"certificateAuthority": r.ClusterCA,
				"cidr":                 r.ServiceCIDR,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	return map[string]string{"aws.json": string(encoded), "nodeconfig.yaml": string(bootstrap)}, nil
}

func Seed(ctx context.Context, config aws.Config, cluster, endpoint, cidr string, ca []byte, fixture FixtureConfig) (*FixtureResources, error) {
	ec := ec2.NewFromConfig(config)
	vpcID, err := seedVPC(ctx, ec, cluster, fixture.VPCCIDR)
	if err != nil {
		return nil, err
	}
	subnetID, err := seedSubnet(ctx, ec, cluster, vpcID, config.Region+"a", fixture.SubnetCIDR)
	if err != nil {
		return nil, err
	}
	groupID, err := seedSecurityGroup(ctx, ec, cluster, vpcID)
	if err != nil {
		return nil, err
	}
	imageID, err := seedImage(ctx, ec, cluster, fixture.RootVolumeSizeGiB)
	if err != nil {
		return nil, err
	}
	roleARN, err := seedIAM(ctx, iam.NewFromConfig(config), cluster)
	if err != nil {
		return nil, err
	}
	current, err := seedCluster(ctx, eks.NewFromConfig(config), cluster, roleARN, subnetID, groupID, cidr, fixture.EKSVersion)
	if err != nil {
		return nil, err
	}
	encodedCA := base64.StdEncoding.EncodeToString(ca)
	if current == nil ||
		aws.ToString(current.Endpoint) != endpoint ||
		current.CertificateAuthority == nil ||
		aws.ToString(current.CertificateAuthority.Data) != encodedCA {
		return nil, fmt.Errorf("EKS metadata does not point at the target Kind cluster; use this checkout's cloudemu image")
	}
	return &FixtureResources{
		ClusterName: cluster, Region: config.Region, SubnetID: subnetID, SecurityGroupID: groupID,
		AMIID: imageID, InstanceProfile: cluster + "-node", RoleARN: roleARN,
		ClusterEndpoint: endpoint, ClusterCA: encodedCA, ServiceCIDR: cidr,
	}, nil
}

func seedCluster(ctx context.Context, client *eks.Client, name, role, subnet, group, cidr, version string) (*ekstypes.Cluster, error) {
	current, err := client.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(name)})
	if err == nil {
		return current.Cluster, nil
	}
	if !missing(err, "ResourceNotFoundException") {
		return nil, err
	}
	out, err := client.CreateCluster(ctx, &eks.CreateClusterInput{
		Name: aws.String(name), Version: aws.String(version), RoleArn: aws.String(role),
		ResourcesVpcConfig:      &ekstypes.VpcConfigRequest{SubnetIds: []string{subnet}, SecurityGroupIds: []string{group}},
		KubernetesNetworkConfig: &ekstypes.KubernetesNetworkConfigRequest{ServiceIpv4Cidr: aws.String(cidr), IpFamily: ekstypes.IpFamilyIpv4},
		Tags:                    map[string]string{discoveryTag: name},
	})
	if err != nil {
		return nil, err
	}
	return out.Cluster, nil
}

func tags(cluster string) []types.Tag {
	return []types.Tag{{Key: aws.String(discoveryTag), Value: aws.String(cluster)}}
}

func filters(cluster string) []types.Filter {
	return []types.Filter{{Name: aws.String("tag:" + discoveryTag), Values: []string{cluster}}}
}

func networkFilters(cluster, vpc string) []types.Filter {
	return append(filters(cluster), types.Filter{Name: aws.String("vpc-id"), Values: []string{vpc}})
}

func seedVPC(ctx context.Context, client *ec2.Client, cluster, cidr string) (string, error) {
	current, err := client.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{Filters: filters(cluster)})
	if err != nil {
		return "", err
	}
	if len(current.Vpcs) > 0 {
		return aws.ToString(current.Vpcs[0].VpcId), nil
	}
	out, err := client.CreateVpc(ctx, &ec2.CreateVpcInput{
		CidrBlock:         aws.String(cidr),
		TagSpecifications: []types.TagSpecification{{ResourceType: types.ResourceTypeVpc, Tags: tags(cluster)}},
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.Vpc.VpcId), nil
}

func seedSubnet(ctx context.Context, client *ec2.Client, cluster, vpc, zone, cidr string) (string, error) {
	current, err := client.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{Filters: networkFilters(cluster, vpc)})
	if err != nil {
		return "", err
	}
	if len(current.Subnets) > 0 {
		return aws.ToString(current.Subnets[0].SubnetId), nil
	}
	out, err := client.CreateSubnet(ctx, &ec2.CreateSubnetInput{
		VpcId: aws.String(vpc), CidrBlock: aws.String(cidr), AvailabilityZone: aws.String(zone),
		TagSpecifications: []types.TagSpecification{{ResourceType: types.ResourceTypeSubnet, Tags: tags(cluster)}},
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.Subnet.SubnetId), nil
}

func seedSecurityGroup(ctx context.Context, client *ec2.Client, cluster, vpc string) (string, error) {
	current, err := client.DescribeSecurityGroups(ctx, &ec2.DescribeSecurityGroupsInput{Filters: networkFilters(cluster, vpc)})
	if err != nil {
		return "", err
	}
	if len(current.SecurityGroups) > 0 {
		return aws.ToString(current.SecurityGroups[0].GroupId), nil
	}
	out, err := client.CreateSecurityGroup(ctx, &ec2.CreateSecurityGroupInput{
		VpcId: aws.String(vpc), GroupName: aws.String(cluster + "-nodes"), Description: aws.String("Kaptain local development"),
		TagSpecifications: []types.TagSpecification{{ResourceType: types.ResourceTypeSecurityGroup, Tags: tags(cluster)}},
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.GroupId), nil
}

func seedImage(ctx context.Context, client *ec2.Client, cluster string, sizeGiB int32) (string, error) {
	current, err := client.DescribeImages(ctx, &ec2.DescribeImagesInput{
		Filters: []types.Filter{{Name: aws.String("name"), Values: []string{cluster + "-al2023"}}},
	})
	if err != nil {
		return "", err
	}
	if len(current.Images) > 0 {
		return aws.ToString(current.Images[0].ImageId), nil
	}
	out, err := client.RegisterImage(ctx, &ec2.RegisterImageInput{
		Name: aws.String(cluster + "-al2023"), Architecture: types.ArchitectureValuesX8664,
		RootDeviceName: aws.String("/dev/xvda"), VirtualizationType: aws.String("hvm"),
		BlockDeviceMappings: []types.BlockDeviceMapping{{
			DeviceName: aws.String("/dev/xvda"),
			Ebs:        &types.EbsBlockDevice{VolumeSize: aws.Int32(sizeGiB), VolumeType: types.VolumeTypeGp3, DeleteOnTermination: aws.Bool(true)},
		}},
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.ImageId), nil
}

func missing(err error, code string) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == code
}

func seedIAM(ctx context.Context, client *iam.Client, cluster string) (string, error) {
	name := aws.String(cluster + "-node")
	role, err := client.GetRole(ctx, &iam.GetRoleInput{RoleName: name})
	if missing(err, "NoSuchEntity") {
		out, createErr := client.CreateRole(ctx, &iam.CreateRoleInput{
			RoleName:                 name,
			AssumeRolePolicyDocument: aws.String(assumeRolePolicy),
		})
		if createErr != nil {
			return "", createErr
		}
		role = &iam.GetRoleOutput{Role: out.Role}
		err = nil
	}
	if err != nil {
		return "", err
	}
	profile, err := client.GetInstanceProfile(ctx, &iam.GetInstanceProfileInput{InstanceProfileName: name})
	if missing(err, "NoSuchEntity") {
		out, createErr := client.CreateInstanceProfile(ctx, &iam.CreateInstanceProfileInput{InstanceProfileName: name})
		if createErr != nil {
			return "", createErr
		}
		profile = &iam.GetInstanceProfileOutput{InstanceProfile: out.InstanceProfile}
		err = nil
	}
	if err != nil {
		return "", err
	}
	attached := false
	for _, r := range profile.InstanceProfile.Roles {
		if aws.ToString(r.RoleName) == aws.ToString(name) {
			attached = true
		}
	}
	if !attached {
		if _, err := client.AddRoleToInstanceProfile(ctx, &iam.AddRoleToInstanceProfileInput{
			InstanceProfileName: name,
			RoleName:            name,
		}); err != nil {
			return "", err
		}
	}
	return aws.ToString(role.Role.Arn), nil
}
