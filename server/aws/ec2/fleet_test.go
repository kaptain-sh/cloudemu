package ec2_test

import (
	"encoding/base64"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"
	"github.com/stretchr/testify/require"

	"github.com/stackshy/cloudemu/v2/config"
	"github.com/stackshy/cloudemu/v2/internal/idempotency"
	ec2provider "github.com/stackshy/cloudemu/v2/providers/aws/ec2"
	"github.com/stackshy/cloudemu/v2/providers/aws/vpc"
	ec2server "github.com/stackshy/cloudemu/v2/server/aws/ec2"
)

func newFleetClient(t *testing.T, options ...config.Option) *ec2.Client {
	t.Helper()

	opts := config.NewOptions(options...)
	compute, network := ec2provider.New(opts), vpc.New(opts)
	compute.SetSubnetResolver(network)
	ts := httptest.NewServer(ec2server.New(compute, network, opts.AccountID, ec2server.WithClock(opts.Clock)))
	t.Cleanup(ts.Close)

	return ec2.NewFromConfig(aws.Config{
		Region: opts.Region, BaseEndpoint: aws.String(ts.URL),
		Credentials: credentials.NewStaticCredentialsProvider("test", "test", ""),
	})
}

func TestDescribeInstanceTypeOfferings(t *testing.T) {
	client := newFleetClient(t)
	ctx := t.Context()
	const zone = "us-east-1-az1"

	input := &ec2.DescribeInstanceTypeOfferingsInput{
		LocationType: types.LocationTypeAvailabilityZoneId, MaxResults: aws.Int32(1),
		Filters: []types.Filter{
			{Name: aws.String("location"), Values: []string{zone}},
			{Name: aws.String("instance-type"), Values: []string{"t3.micro", "m5.large"}},
		},
	}
	var names []types.InstanceType
	pages := ec2.NewDescribeInstanceTypeOfferingsPaginator(client, input)
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		require.NoError(t, err)
		require.Len(t, page.InstanceTypeOfferings, 1)
		names = append(names, page.InstanceTypeOfferings[0].InstanceType)
	}

	require.ElementsMatch(t, []types.InstanceType{types.InstanceTypeT3Micro, types.InstanceTypeM5Large}, names)
}

func newFleetInput(t *testing.T, options ...config.Option) (*ec2.Client, *ec2.CreateFleetInput) {
	t.Helper()

	client := newFleetClient(t, options...)
	lt, err := client.CreateLaunchTemplate(t.Context(), &ec2.CreateLaunchTemplateInput{
		LaunchTemplateName: aws.String("nodes"),
		LaunchTemplateData: &types.RequestLaunchTemplateData{
			ImageId: aws.String("ami-test"), InstanceType: types.InstanceTypeT3Micro,
			UserData: aws.String(base64.StdEncoding.EncodeToString([]byte("node bootstrap"))),
			TagSpecifications: []types.LaunchTemplateTagSpecificationRequest{{
				ResourceType: types.ResourceTypeInstance,
				Tags:         []types.Tag{{Key: aws.String("pool"), Value: aws.String("workers")}},
			}},
		},
	})
	require.NoError(t, err)

	return client, &ec2.CreateFleetInput{
		Type: types.FleetTypeInstant, ClientToken: aws.String("test-fleet"),
		TargetCapacitySpecification: &types.TargetCapacitySpecificationRequest{
			TotalTargetCapacity: aws.Int32(1), DefaultTargetCapacityType: types.DefaultTargetCapacityTypeOnDemand,
		},
		LaunchTemplateConfigs: []types.FleetLaunchTemplateConfigRequest{{
			LaunchTemplateSpecification: &types.FleetLaunchTemplateSpecificationRequest{
				LaunchTemplateId: lt.LaunchTemplate.LaunchTemplateId, Version: aws.String("$Latest"),
			},
		}},
	}
}

func TestCreateFleet(t *testing.T) {
	client, input := newFleetInput(t)
	ctx := t.Context()
	input.TargetCapacitySpecification = &types.TargetCapacitySpecificationRequest{
		TotalTargetCapacity: aws.Int32(2), OnDemandTargetCapacity: aws.Int32(1),
		DefaultTargetCapacityType: types.DefaultTargetCapacityTypeSpot,
	}
	input.LaunchTemplateConfigs[0].Overrides = []types.FleetLaunchTemplateOverridesRequest{
		{SubnetId: aws.String("subnet-missing")},
		{AvailabilityZone: aws.String("us-east-1b"), InstanceType: types.InstanceTypeM5Large},
	}

	out, err := client.CreateFleet(ctx, input)
	require.NoError(t, err)
	require.Len(t, out.Errors, 2)
	require.Equal(t, "InvalidSubnetID.NotFound", aws.ToString(out.Errors[0].ErrorCode))
	require.Len(t, out.Instances, 2)
	require.ElementsMatch(t, []types.InstanceLifecycle{types.InstanceLifecycleOnDemand, types.InstanceLifecycleSpot},
		[]types.InstanceLifecycle{out.Instances[0].Lifecycle, out.Instances[1].Lifecycle})

	found, err := client.DescribeInstances(ctx, &ec2.DescribeInstancesInput{Filters: []types.Filter{
		{Name: aws.String("tag:pool"), Values: []string{"workers"}},
		{Name: aws.String("availability-zone"), Values: []string{"us-east-1b"}},
		{Name: aws.String("instance-lifecycle"), Values: []string{"spot"}},
	}})
	require.NoError(t, err)
	require.Len(t, found.Reservations, 1)
	require.Equal(t, types.InstanceTypeM5Large, found.Reservations[0].Instances[0].InstanceType)
}

func TestCreateFleetOverrides(t *testing.T) {
	client, input := newFleetInput(t, config.WithRegion("us-west-2"))
	input.OnDemandOptions = &types.OnDemandOptionsRequest{AllocationStrategy: types.FleetOnDemandAllocationStrategyPrioritized}
	launch := &input.LaunchTemplateConfigs[0]
	launch.LaunchTemplateSpecification.LaunchTemplateSpecificationUserData = aws.String(
		base64.StdEncoding.EncodeToString([]byte("custom bootstrap")))
	launch.Overrides = []types.FleetLaunchTemplateOverridesRequest{
		{InstanceType: types.InstanceTypeM5Large},
		{InstanceType: types.InstanceTypeC5Large, Priority: aws.Float64(1)},
		{InstanceType: types.InstanceTypeT3Small, Priority: aws.Float64(0)},
	}

	out, err := client.CreateFleet(t.Context(), input)
	require.NoError(t, err)
	require.Empty(t, out.Errors)
	require.Len(t, out.Instances, 1)
	group := out.Instances[0]
	require.Equal(t, types.InstanceTypeT3Small, group.InstanceType)
	require.Equal(t, "us-west-2a", aws.ToString(group.AvailabilityZone))
	attr, err := client.DescribeInstanceAttribute(t.Context(), &ec2.DescribeInstanceAttributeInput{
		InstanceId: aws.String(group.InstanceIds[0]), Attribute: types.InstanceAttributeNameUserData,
	})
	require.NoError(t, err)
	require.Equal(t, launch.LaunchTemplateSpecification.LaunchTemplateSpecificationUserData, attr.UserData.Value)
}

func TestCreateFleetClientToken(t *testing.T) {
	clock := config.NewFakeClock(time.Unix(0, 0))
	client, input := newFleetInput(t, config.WithClock(clock))
	ctx := t.Context()
	out, err := client.CreateFleet(ctx, input)
	require.NoError(t, err)

	retry, err := client.CreateFleet(ctx, input)
	require.NoError(t, err)
	require.Equal(t, out.FleetId, retry.FleetId)
	require.Equal(t, out.Instances, retry.Instances)

	input.TargetCapacitySpecification.TotalTargetCapacity = aws.Int32(2)
	_, err = client.CreateFleet(ctx, input)
	var apiErr smithy.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, "IdempotentParameterMismatch", apiErr.ErrorCode())

	clock.Advance(idempotency.DefaultTTL)
	fresh, err := client.CreateFleet(ctx, input)
	require.NoError(t, err)
	require.NotEqual(t, out.FleetId, fresh.FleetId)
	require.Len(t, fresh.Instances[0].InstanceIds, 2)
}

func TestCreateFleetValidation(t *testing.T) {
	client, input := newFleetInput(t)
	input.DryRun = aws.Bool(true)
	_, err := client.CreateFleet(t.Context(), input)
	require.ErrorContains(t, err, "DryRunOperation")
	input.DryRun = nil

	for _, kind := range []types.FleetType{types.FleetTypeMaintain, types.FleetTypeRequest, ""} {
		input.Type = kind
		_, err := client.CreateFleet(t.Context(), input)
		require.ErrorContains(t, err, "instant")
	}

	input.Type = types.FleetTypeInstant
	input.LaunchTemplateConfigs[0].LaunchTemplateSpecification.Version = nil
	_, err = client.CreateFleet(t.Context(), input)
	require.ErrorContains(t, err, "Version")

	out, err := client.DescribeInstances(t.Context(), &ec2.DescribeInstancesInput{})
	require.NoError(t, err)
	require.Empty(t, out.Reservations)
}
