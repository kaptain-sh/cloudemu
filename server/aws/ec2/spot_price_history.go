package ec2

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/stackshy/cloudemu/v2/server/wire/awsquery"
	"github.com/stackshy/cloudemu/v2/services/pricing"
)

type spotPriceXML struct {
	InstanceType       string    `xml:"instanceType"`
	AvailabilityZone   string    `xml:"availabilityZone"`
	AvailabilityZoneID string    `xml:"availabilityZoneId"`
	ProductDescription string    `xml:"productDescription"`
	SpotPrice          string    `xml:"spotPrice"`
	Timestamp          time.Time `xml:"timestamp"`
}

type describeSpotPriceHistoryResponse struct {
	XMLName   xml.Name       `xml:"DescribeSpotPriceHistoryResponse"`
	Xmlns     string         `xml:"xmlns,attr"`
	RequestID string         `xml:"requestId"`
	History   []spotPriceXML `xml:"spotPriceHistorySet>item"`
	NextToken string         `xml:"nextToken,omitempty"`
}

func (h *Handler) describeSpotPriceHistory(w http.ResponseWriter, r *http.Request) {
	if r.Form.Get("DryRun") == formTrue {
		awsquery.WriteXMLError(w, http.StatusPreconditionFailed, "DryRunOperation", "Request would have succeeded")
		return
	}

	if raw := r.Form.Get("MaxResults"); raw != "" {
		if n, err := strconv.Atoi(raw); err != nil || n < 1 || n > maxDescribeResults {
			writeErr(w, newInvalidParameterErr("Invalid MaxResults"))
			return
		}
	}

	at, err := spotQuoteTime(r.Form, h.clock.Now())
	if err != nil {
		writeErr(w, err)
		return
	}

	filters, err := spotPriceFilters(r.Form)
	if err != nil {
		writeErr(w, err)
		return
	}

	quotes := spotQuotes(regionFromRequest(r), filters, at)
	page, next := pageNetworkingXML(quotes, r, func(q spotPriceXML) string {
		return q.AvailabilityZone + "/" + q.InstanceType
	})
	awsquery.WriteXMLResponse(w, describeSpotPriceHistoryResponse{
		Xmlns: awsquery.Namespace, RequestID: awsquery.RequestID, History: page, NextToken: next,
	})
}

// EC2 includes the price in effect at StartTime. Model a single hourly quote
// per offering with no further price changes during the requested window.
func spotQuoteTime(form url.Values, now time.Time) (time.Time, error) {
	end := now

	if raw := form.Get("EndTime"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, newInvalidParameterErr("Invalid EndTime")
		}

		end = t
	}

	start := end

	if raw := form.Get("StartTime"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil || t.After(end) {
			return time.Time{}, newInvalidParameterErr("Invalid StartTime")
		}

		start = t
	}

	return start.UTC().Truncate(time.Hour), nil
}

func spotPriceFilters(form url.Values) ([]awsquery.Filter, error) {
	zone, zoneID := form.Get("AvailabilityZone"), form.Get("AvailabilityZoneId")
	if zone != "" && zoneID != "" {
		return nil, newInvalidParameterErr("Specify only one of AvailabilityZone and AvailabilityZoneId")
	}

	filters := awsquery.Filters(form)

	if zone != "" {
		filters = append(filters, awsquery.Filter{Name: filterAvailabilityZone, Values: []string{zone}})
	}

	if zoneID != "" {
		filters = append(filters, awsquery.Filter{Name: locationAvailabilityZoneID, Values: []string{zoneID}})
	}

	if names := awsquery.ListStrings(form, "InstanceType"); len(names) > 0 {
		filters = append(filters, awsquery.Filter{Name: riFilterInstanceType, Values: names})
	}

	if products := awsquery.ListStrings(form, "ProductDescription"); len(products) > 0 {
		filters = append(filters, awsquery.Filter{Name: riFilterProductDescription, Values: products})
	}

	return filters, validateNetworkingFilters(filters, matchSpotPrice)
}

func spotQuotes(region string, filters []awsquery.Filter, at time.Time) []spotPriceXML {
	// Use a fixed share of the regional On-Demand rate per zone so clients
	// can compare synthetic Spot prices without a separate SKU catalog.
	fractions := [azCount]float64{0.30, 0.35, 0.40}
	zones := availabilityZones(region)
	quotes := make([]spotPriceXML, 0, len(zones)*len(knownInstanceTypes))

	for name := range knownInstanceTypes {
		hourly := pricing.Monthly("aws", "compute", "Instance", name, region, nil) / pricing.HoursPerMonth

		for i, az := range zones {
			quote := spotPriceXML{
				InstanceType: name, AvailabilityZone: az.ZoneName, AvailabilityZoneID: az.ZoneID,
				ProductDescription: productLinuxUNIX, Timestamp: at,
				SpotPrice: strconv.FormatFloat(hourly*fractions[i], 'f', 6, 64),
			}
			if matchNetworkingFilters(&quote, filters, matchSpotPrice) {
				quotes = append(quotes, quote)
			}
		}
	}

	return quotes
}

func matchSpotPrice(q *spotPriceXML, f awsquery.Filter) (matched, known bool) {
	switch f.Name {
	case filterAvailabilityZone:
		return matchesTagValue(f.Values, q.AvailabilityZone), true
	case locationAvailabilityZoneID:
		return matchesTagValue(f.Values, q.AvailabilityZoneID), true
	case riFilterInstanceType:
		return matchesTagValue(f.Values, q.InstanceType), true
	case riFilterProductDescription:
		return matchesTagValue(f.Values, q.ProductDescription), true
	case "spot-price":
		return matchesTagValue(f.Values, q.SpotPrice), true
	case "timestamp":
		return matchesTagValue(f.Values, q.Timestamp.Format("Mon Jan 02 15:04:05 MST 2006")), true
	default:
		return false, false
	}
}
