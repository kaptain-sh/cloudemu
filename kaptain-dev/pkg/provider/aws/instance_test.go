// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package aws

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

type ec2Stub struct {
	instance types.Instance
	failPage bool
}

func (s *ec2Stub) DescribeInstances(_ context.Context,
	in *ec2.DescribeInstancesInput,
	_ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	if s.failPage {
		if aws.ToString(in.NextToken) != "" {
			return nil, errors.New("page unavailable")
		}
		return &ec2.DescribeInstancesOutput{NextToken: aws.String("next")}, nil
	}
	out := &ec2.DescribeInstancesOutput{}
	if s.instance.InstanceId != nil {
		out.Reservations = []types.Reservation{{Instances: []types.Instance{s.instance}}}
	}
	return out, nil
}

func (s *ec2Stub) DescribeInstanceTypes(context.Context,
	*ec2.DescribeInstanceTypesInput,
	...func(*ec2.Options)) (*ec2.DescribeInstanceTypesOutput, error) {
	info := types.InstanceTypeInfo{
		VCpuInfo:   &types.VCpuInfo{DefaultVCpus: aws.Int32(2)},
		MemoryInfo: &types.MemoryInfo{SizeInMiB: aws.Int64(8192)},
		NetworkInfo: &types.NetworkInfo{
			MaximumNetworkInterfaces:  aws.Int32(3),
			Ipv4AddressesPerInterface: aws.Int32(10),
		},
		ProcessorInfo: &types.ProcessorInfo{SupportedArchitectures: []types.ArchitectureType{types.ArchitectureTypeX8664}},
	}
	return &ec2.DescribeInstanceTypesOutput{InstanceTypes: []types.InstanceTypeInfo{info}}, nil
}

func (s *ec2Stub) DescribeInstanceAttribute(context.Context,
	*ec2.DescribeInstanceAttributeInput,
	...func(*ec2.Options)) (*ec2.DescribeInstanceAttributeOutput, error) {
	payload := `apiVersion: node.eks.aws/v1alpha1
kind: NodeConfig
spec:
  cluster:
    name: kind
    apiServerEndpoint: https://kubernetes.default.svc
    certificateAuthority: Y2E=
    cidr: 10.96.0.0/12
  kubelet:
    config:
      maxPods: 20
      kubeReserved: {cpu: 100m, memory: 256Mi}
      systemReserved: {cpu: 50m}
    flags: ["--node-labels=team=batch", "--register-with-taints=workload=batch:NoSchedule"]
`
	data := base64.StdEncoding.EncodeToString([]byte(payload))
	return &ec2.DescribeInstanceAttributeOutput{UserData: &types.AttributeValue{Value: aws.String(data)}}, nil
}

func (s *ec2Stub) DescribeVolumes(context.Context, *ec2.DescribeVolumesInput, ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	return &ec2.DescribeVolumesOutput{Volumes: []types.Volume{{Size: aws.Int32(40)}}}, nil
}

func TestInstanceNodes(t *testing.T) {
	ctx := context.Background()
	cloud := &ec2Stub{instance: types.Instance{InstanceId: aws.String("i-1234"),
		InstanceType:   types.InstanceTypeM5Large,
		Placement:      &types.Placement{AvailabilityZone: aws.String("us-east-1a")},
		PrivateDnsName: aws.String("ip-10-77-1-10.ec2.internal"),
		State:          &types.InstanceState{Name: types.InstanceStateNameRunning},
		RootDeviceName: aws.String("/dev/xvda"),
		BlockDeviceMappings: []types.InstanceBlockDeviceMapping{{DeviceName: aws.String("/dev/xvda"),
			Ebs: &types.EbsInstanceBlockDevice{VolumeId: aws.String("vol-1234")}}}}}
	provider := NewProvider(aws.Config{Region: "us-east-1"}, "kind", "https://kubernetes.default.svc", []byte("ca"))
	provider.ec2 = cloud
	nodes, err := provider.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const id = "aws:///us-east-1a/i-1234"
	node := nodes[id]
	if node == nil || node.Spec.ProviderID != id || node.Name != aws.ToString(cloud.instance.PrivateDnsName) ||
		node.Labels["team"] != "batch" || len(node.Spec.Taints) != 1 {
		t.Fatalf("registration: %+v", node)
	}
	if node.Status.Allocatable.Cpu().MilliValue() != 1850 ||
		node.Status.Capacity.StorageEphemeral().Value() != 40*1024*1024*1024 ||
		node.Status.Allocatable.Pods().Value() != 20 {
		t.Fatalf("resources: %+v", node.Status)
	}

	cloud.instance.State.Name = types.InstanceStateNamePending
	nodes, err = provider.ListNodes(ctx)
	if node, ok := nodes[id]; err != nil || !ok || node != nil {
		t.Fatalf("pending instance should retain its Node: nodes=%v err=%v", nodes, err)
	}
	cloud.instance.State.Name = types.InstanceStateNameTerminated
	if nodes, err := provider.ListNodes(ctx); err != nil || len(nodes) != 0 {
		t.Fatalf("terminated instance should disappear: nodes=%v err=%v", nodes, err)
	}
	cloud.failPage = true
	if nodes, err := provider.ListNodes(ctx); err == nil || nodes != nil {
		t.Fatal("expected failed pagination to discard the snapshot")
	}
}
