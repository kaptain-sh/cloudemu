package ec2

import (
	"cmp"
	"encoding/xml"
	"net/http"
	"strconv"

	"github.com/stackshy/cloudemu/v2/server/wire/awsquery"
)

const locationAvailabilityZoneID = "availability-zone-id"

type instanceTypeOfferingXML struct {
	InstanceType string `xml:"instanceType"`
	LocationType string `xml:"locationType"`
	Location     string `xml:"location"`
}

type describeInstanceTypeOfferingsResponse struct {
	XMLName   xml.Name                  `xml:"DescribeInstanceTypeOfferingsResponse"`
	Xmlns     string                    `xml:"xmlns,attr"`
	RequestID string                    `xml:"requestId"`
	Offerings []instanceTypeOfferingXML `xml:"instanceTypeOfferingSet>item"`
	NextToken string                    `xml:"nextToken,omitempty"`
}

func matchOffering(o *instanceTypeOfferingXML, f awsquery.Filter) (matched, known bool) {
	switch f.Name {
	case "instance-type":
		return matchesTagValue(f.Values, o.InstanceType), true
	case "location":
		return matchesTagValue(f.Values, o.Location), true
	default:
		return false, false
	}
}

// Every type advertised by DescribeInstanceTypes is available in each modeled AZ.
func (*Handler) describeInstanceTypeOfferings(w http.ResponseWriter, r *http.Request) {
	if r.Form.Get("DryRun") == formTrue {
		awsquery.WriteXMLError(w, http.StatusPreconditionFailed, "DryRunOperation", "Request would have succeeded")
		return
	}

	filters := awsquery.Filters(r.Form)
	if err := validateNetworkingFilters(filters, matchOffering); err != nil {
		writeErr(w, err)
		return
	}

	if raw := r.Form.Get("MaxResults"); raw != "" {
		if n, err := strconv.Atoi(raw); err != nil || n < 1 || n > maxDescribeResults {
			writeErr(w, newInvalidParameterErr("Invalid MaxResults"))
			return
		}
	}

	kind := cmp.Or(r.Form.Get("LocationType"), "region")

	offerings, err := matchingOfferings(regionFromRequest(r), kind, filters)
	if err != nil {
		writeErr(w, err)
		return
	}

	page, next := pageNetworkingXML(offerings, r, func(o instanceTypeOfferingXML) string {
		return o.Location + "/" + o.InstanceType
	})
	awsquery.WriteXMLResponse(w, describeInstanceTypeOfferingsResponse{
		Xmlns: awsquery.Namespace, RequestID: awsquery.RequestID, Offerings: page, NextToken: next,
	})
}

func matchingOfferings(region, kind string, filters []awsquery.Filter) ([]instanceTypeOfferingXML, error) {
	var offerings []instanceTypeOfferingXML

	add := func(location string) {
		for name := range knownInstanceTypes {
			o := instanceTypeOfferingXML{InstanceType: name, LocationType: kind, Location: location}
			if matchNetworkingFilters(&o, filters, matchOffering) {
				offerings = append(offerings, o)
			}
		}
	}

	switch kind {
	case "region":
		add(region)
	case filterAvailabilityZone:
		for _, zone := range availabilityZones(region) {
			add(zone.ZoneName)
		}
	case locationAvailabilityZoneID:
		for _, zone := range availabilityZones(region) {
			add(zone.ZoneID)
		}
	case "outpost":
		// No Outposts are modeled.
	default:
		return nil, newInvalidParameterErr("Invalid LocationType: " + kind)
	}

	return offerings, nil
}
