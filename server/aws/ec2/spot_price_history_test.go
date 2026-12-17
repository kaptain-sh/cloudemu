package ec2_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/stretchr/testify/require"

	"github.com/stackshy/cloudemu/v2/config"
)

func TestDescribeSpotPriceHistory(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 30, 0, 0, time.UTC)
	client := newFleetClient(t, config.WithRegion("eu-west-1"), config.WithClock(config.NewFakeClock(now)))
	pages := ec2.NewDescribeSpotPriceHistoryPaginator(client, &ec2.DescribeSpotPriceHistoryInput{
		ProductDescriptions: []string{"Linux/UNIX"}, StartTime: &now,
		InstanceTypes: []types.InstanceType{types.InstanceTypeM5Large}, MaxResults: aws.Int32(1),
	})

	prices := make(map[string]float64)
	for pages.HasMorePages() {
		page, err := pages.NextPage(t.Context())
		require.NoError(t, err)
		require.Len(t, page.SpotPriceHistory, 1)

		q := page.SpotPriceHistory[0]
		require.Equal(t, types.InstanceTypeM5Large, q.InstanceType)
		require.Equal(t, types.RIProductDescriptionLinuxUnix, q.ProductDescription)
		require.Equal(t, now.Truncate(time.Hour), aws.ToTime(q.Timestamp))
		price, err := strconv.ParseFloat(aws.ToString(q.SpotPrice), 64)
		require.NoError(t, err)
		require.Positive(t, price)
		zone := aws.ToString(q.AvailabilityZone)
		require.NotContains(t, prices, zone)
		prices[zone] = price
	}

	require.Len(t, prices, 3)
	require.Contains(t, prices, "eu-west-1a")
	require.Contains(t, prices, "eu-west-1b")
	require.Contains(t, prices, "eu-west-1c")
	require.NotEqual(t, prices["eu-west-1a"], prices["eu-west-1b"])
}

func TestSpotPriceHistoryFilters(t *testing.T) {
	client := newFleetClient(t)
	input := &ec2.DescribeSpotPriceHistoryInput{
		AvailabilityZoneId: aws.String("us-east-1-az2"),
		Filters:            []types.Filter{{Name: aws.String("instance-type"), Values: []string{"t3.micro"}}},
	}
	out, err := client.DescribeSpotPriceHistory(t.Context(), input)
	require.NoError(t, err)
	require.Len(t, out.SpotPriceHistory, 1)
	require.Equal(t, "us-east-1b", aws.ToString(out.SpotPriceHistory[0].AvailabilityZone))
	require.Equal(t, types.InstanceTypeT3Micro, out.SpotPriceHistory[0].InstanceType)

	input.ProductDescriptions = []string{"Windows"}
	out, err = client.DescribeSpotPriceHistory(t.Context(), input)
	require.NoError(t, err)
	require.Empty(t, out.SpotPriceHistory)
}
