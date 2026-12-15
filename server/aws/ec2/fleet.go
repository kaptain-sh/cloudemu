package ec2

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/stackshy/cloudemu/v2/config"
	cerrors "github.com/stackshy/cloudemu/v2/errors"
	"github.com/stackshy/cloudemu/v2/internal/idempotency"
	"github.com/stackshy/cloudemu/v2/internal/idgen"
	"github.com/stackshy/cloudemu/v2/server/wire/awsquery"
	computedriver "github.com/stackshy/cloudemu/v2/services/compute/driver"
	netdriver "github.com/stackshy/cloudemu/v2/services/networking/driver"
)

const (
	codeInvalidSubnetID = "InvalidSubnetID.NotFound"
	fleetSpot           = "spot"
	fleetOnDemand       = "on-demand"
	fleetInstant        = "instant"
	maxFleetUnits       = 1000 // Same launch limit as RunInstances.
)

type createFleetResponse struct {
	XMLName   xml.Name           `xml:"CreateFleetResponse"`
	Xmlns     string             `xml:"xmlns,attr"`
	RequestID string             `xml:"requestId"`
	FleetID   string             `xml:"fleetId"`
	Instances []fleetInstanceXML `xml:"fleetInstanceSet>item"`
	Errors    []fleetErrorXML    `xml:"errorSet>item"`
}

type fleetInstanceXML struct {
	IDs          []string       `xml:"instanceIds>item"`
	InstanceType string         `xml:"instanceType"`
	Lifecycle    string         `xml:"lifecycle"`
	SubnetID     string         `xml:"subnetId,omitempty"`
	Zone         string         `xml:"availabilityZone"`
	ZoneID       string         `xml:"availabilityZoneId"`
	Launch       fleetLaunchXML `xml:"launchTemplateAndOverrides"`
}

type fleetErrorXML struct {
	Code      string         `xml:"errorCode"`
	Message   string         `xml:"errorMessage"`
	Lifecycle string         `xml:"lifecycle"`
	Launch    fleetLaunchXML `xml:"launchTemplateAndOverrides"`
}

type fleetLaunchXML struct {
	ID           string   `xml:"launchTemplateSpecification>launchTemplateId"`
	Name         string   `xml:"launchTemplateSpecification>launchTemplateName"`
	Version      int      `xml:"launchTemplateSpecification>version"`
	InstanceType string   `xml:"overrides>instanceType"`
	SubnetID     string   `xml:"overrides>subnetId,omitempty"`
	Zone         string   `xml:"overrides>availabilityZone,omitempty"`
	ZoneID       string   `xml:"overrides>availabilityZoneId,omitempty"`
	ImageID      string   `xml:"overrides>imageId,omitempty"`
	Priority     *float64 `xml:"overrides>priority,omitempty"`
	Weight       float64  `xml:"overrides>weightedCapacity"`
}

// Cache the whole result so a retry replays both lifecycle batches together.
type fleetCache struct {
	clock   config.Clock
	mu      sync.Mutex
	entries map[string]*fleetRequest
}

type fleetRequest struct {
	hash    [sha256.Size]byte
	expires time.Time
	run     func() (*createFleetResponse, error)
}

func (h *Handler) createFleet(w http.ResponseWriter, r *http.Request) {
	if r.Form.Get("Type") != fleetInstant {
		writeErr(w, newInvalidParameterErr("Only fleets of type instant are supported"))
		return
	}

	if r.Form.Get("DryRun") == formTrue {
		awsquery.WriteXMLError(w, http.StatusPreconditionFailed, "DryRunOperation", "Request would have succeeded")
		return
	}

	hash := sha256.Sum256([]byte(r.Form.Encode()))
	req := h.fleetRequest(r, hash)

	if req.hash != hash {
		awsquery.WriteXMLError(w, http.StatusBadRequest, "IdempotentParameterMismatch",
			"ClientToken was already used with different parameters")
		return
	}

	out, err := req.run()
	if err != nil {
		writeLaunchTemplateErr(w, err)
		return
	}

	awsquery.WriteXMLResponse(w, out)
}

// Only requests sharing a token wait for each other. Expiry starts after launch.
func (h *Handler) fleetRequest(r *http.Request, hash [sha256.Size]byte) *fleetRequest {
	key := idempotency.Scoped(r.Form.Get("ClientToken"), regionFromRequest(r))
	if key == "" {
		return &fleetRequest{hash: hash, run: func() (*createFleetResponse, error) { return h.launchFleet(r) }}
	}

	cache := &h.fleets
	cache.mu.Lock()
	defer cache.mu.Unlock()

	now := cache.clock.Now()

	maps.DeleteFunc(cache.entries, func(_ string, req *fleetRequest) bool {
		return !req.expires.IsZero() && !now.Before(req.expires)
	})

	if req := cache.entries[key]; req != nil {
		return req
	}

	req := &fleetRequest{hash: hash}
	req.run = sync.OnceValues(func() (*createFleetResponse, error) {
		out, err := h.launchFleet(r)

		cache.mu.Lock()
		defer cache.mu.Unlock()

		if err != nil {
			delete(cache.entries, key)
		} else {
			req.expires = cache.clock.Now().Add(idempotency.DefaultTTL)
		}

		return out, err
	})
	cache.entries[key] = req

	return req
}

type fleetTarget struct {
	lifecycle   string
	units       int
	prioritized bool
}

func fleetUnits(value string) int {
	n, err := strconv.Atoi(cmp.Or(value, "0"))
	if err != nil || n < 0 || n > maxFleetUnits {
		return -1
	}

	return n
}

func fleetTargets(form url.Values) ([]fleetTarget, error) {
	const prefix = "TargetCapacitySpecification."

	if unit := form.Get(prefix + "TargetCapacityUnitType"); unit != "" && unit != "units" {
		return nil, newInvalidParameterErr("Only unit-based fleet capacity is supported")
	}

	total := fleetUnits(form.Get(prefix + "TotalTargetCapacity"))
	od := fleetUnits(form.Get(prefix + "OnDemandTargetCapacity"))
	spot := fleetUnits(form.Get(prefix + "SpotTargetCapacity"))

	if total < 1 || od < 0 || spot < 0 || od+spot > total {
		return nil, newInvalidParameterErr("Invalid fleet target capacity")
	}

	switch form.Get(prefix + "DefaultTargetCapacityType") {
	case "", fleetSpot:
		spot = total - od
	case fleetOnDemand:
		od = total - spot
	default:
		return nil, newInvalidParameterErr("Invalid DefaultTargetCapacityType")
	}

	return []fleetTarget{
		{fleetOnDemand, od, form.Get("OnDemandOptions.AllocationStrategy") == "prioritized"},
		{fleetSpot, spot, form.Get("SpotOptions.AllocationStrategy") == "capacity-optimized-prioritized"},
	}, nil
}

type fleetCandidate struct {
	base   *computedriver.InstanceConfig
	launch fleetLaunchXML
}

// Missing priority ranks below every explicit value, including zero.
func (c *fleetCandidate) precedes(other *fleetCandidate) bool {
	a, b := c.launch.Priority, other.launch.Priority
	return a != nil && (b == nil || *a < *b)
}

func (h *Handler) launchFleet(r *http.Request) (*createFleetResponse, error) {
	targets, err := fleetTargets(r.Form)
	if err != nil {
		return nil, err
	}

	candidates, err := h.fleetCandidates(r)
	if err != nil {
		return nil, err
	}

	if h.vpc == nil {
		return nil, cerrors.New(cerrors.Unimplemented, "CreateFleet requires VPC networking")
	}

	subnets, err := h.vpc.DescribeSubnets(r.Context(), nil)
	if err != nil {
		return nil, err
	}

	zones := availabilityZones(regionFromRequest(r))
	out := &createFleetResponse{Xmlns: awsquery.Namespace, RequestID: awsquery.RequestID, FleetID: "fleet-" + idgen.UUID()}

	for _, target := range targets {
		if target.units == 0 {
			continue
		}

		ordered := candidates
		if target.prioritized {
			ordered = slices.Clone(candidates)
			sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].precedes(&ordered[j]) })
		}

		for i := range ordered {
			group, failure := h.launchCandidate(r.Context(), target, &ordered[i], zones, subnets)
			if failure != nil {
				out.Errors = append(out.Errors, *failure)
				continue
			}

			out.Instances = append(out.Instances, group)

			break
		}
	}

	return out, nil
}

// Resolve every template before launching. Each override is a separate candidate.
func (h *Handler) fleetCandidates(r *http.Request) ([]fleetCandidate, error) {
	versioner, ok := h.compute.(computedriver.LaunchTemplateVersioner)
	if !ok {
		return nil, cerrors.New(cerrors.Unimplemented, "CreateFleet requires launch templates")
	}

	var candidates []fleetCandidate

	tags := mergeTagSpecs(awsquery.TagSpecs(r.Form), "instance")

	for _, i := range awsquery.CollectIndices(r.Form, "LaunchTemplateConfigs") {
		base := "LaunchTemplateConfigs." + strconv.Itoa(i)
		spec := base + ".LaunchTemplateSpecification."
		name, id := r.Form.Get(spec+"LaunchTemplateName"), r.Form.Get(spec+"LaunchTemplateId")
		version := r.Form.Get(spec + "Version")

		if (name == "") == (id == "") {
			return nil, newInvalidParameterErr("Specify exactly one launch template ID or name")
		}

		ver, err := resolveLaunchTemplateVersion(r.Context(), versioner, name, id, version)
		if err != nil {
			return nil, err
		}

		cfg := &ver.InstanceConfig

		if key := spec + "LaunchTemplateSpecificationUserData"; r.Form.Has(key) {
			cfg.UserData = decodeUserData(r.Form.Get(key))
		}

		merged := make(map[string]string)
		maps.Copy(merged, cfg.Tags)
		maps.Copy(merged, tags)
		cfg.Tags = merged

		overrides := awsquery.CollectIndices(r.Form, base+".Overrides")
		if len(overrides) == 0 {
			overrides = []int{1} // Use the template's own instance type and subnet.
		}

		for _, j := range overrides {
			prefix := base + ".Overrides." + strconv.Itoa(j) + "."

			launch, err := fleetOverride(r.Form, prefix, ver)
			if err != nil {
				return nil, err
			}

			candidates = append(candidates, fleetCandidate{base: cfg, launch: launch})
		}
	}

	if len(candidates) == 0 {
		return nil, newInvalidParameterErr("LaunchTemplateConfigs is required")
	}

	return candidates, nil
}

func fleetOverride(form url.Values, prefix string, ver *computedriver.LaunchTemplateVersion) (fleetLaunchXML, error) {
	cfg := &ver.InstanceConfig
	launch := fleetLaunchXML{
		ID: ver.LaunchTemplateID, Name: ver.LaunchTemplateName, Version: ver.VersionNumber,
		InstanceType: cmp.Or(form.Get(prefix+"InstanceType"), cfg.InstanceType),
		ImageID:      cmp.Or(form.Get(prefix+"ImageId"), cfg.ImageID),
		SubnetID:     cmp.Or(form.Get(prefix+"SubnetId"), cfg.SubnetID),
		Zone:         form.Get(prefix + "AvailabilityZone"),
		ZoneID:       form.Get(prefix + "AvailabilityZoneId"),
	}

	if key := prefix + "Priority"; form.Has(key) {
		n, err := strconv.ParseFloat(form.Get(key), 64)
		if err != nil || n < 0 || math.IsInf(n, 0) || math.Trunc(n) != n {
			return launch, newInvalidParameterErr("Invalid override Priority")
		}

		launch.Priority = &n
	}

	weight, err := strconv.ParseFloat(cmp.Or(form.Get(prefix+"WeightedCapacity"), "1"), 64)
	if err != nil || weight < 1 || math.IsNaN(weight) || math.IsInf(weight, 0) {
		return launch, newInvalidParameterErr("Invalid override WeightedCapacity")
	}

	launch.Weight = weight

	return launch, nil
}

// An explicit subnet must belong to the requested zone. Otherwise use that zone's default.
func (l *fleetLaunchXML) place(zones []availabilityZoneXML, subnets []netdriver.SubnetInfo) bool {
	matches := func(want, got string) bool { return want == "" || want == got }

	for _, zone := range zones {
		if !matches(l.Zone, zone.ZoneName) || !matches(l.ZoneID, zone.ZoneID) {
			continue
		}

		for i := range subnets {
			sub := &subnets[i]
			if !matches(sub.AvailabilityZone, zone.ZoneName) {
				continue
			}

			if sub.ID == l.SubnetID || (l.SubnetID == "" && sub.IsDefault) {
				l.SubnetID, l.Zone, l.ZoneID = sub.ID, zone.ZoneName, zone.ZoneID
				return true
			}
		}
	}

	return false
}

func (h *Handler) launchCandidate(
	ctx context.Context, target fleetTarget, candidate *fleetCandidate, zones []availabilityZoneXML, subnets []netdriver.SubnetInfo,
) (fleetInstanceXML, *fleetErrorXML) {
	launch := candidate.launch
	fail := func(code, message string) (fleetInstanceXML, *fleetErrorXML) {
		return fleetInstanceXML{}, &fleetErrorXML{Code: code, Message: message, Lifecycle: target.lifecycle, Launch: launch}
	}

	if _, ok := knownInstanceTypes[launch.InstanceType]; !ok {
		return fail("InvalidInstanceType", "Unknown instance type "+launch.InstanceType)
	}

	if launch.ImageID == "" {
		return fail("MissingParameter", "An ImageId is required")
	}

	if !launch.place(zones, subnets) {
		return fail(codeInvalidSubnetID, "No matching subnet in the requested availability zone")
	}

	cfg := *candidate.base
	cfg.ImageID, cfg.InstanceType, cfg.SubnetID = launch.ImageID, launch.InstanceType, launch.SubnetID
	cfg.Zones, cfg.Priority = []string{launch.Zone}, target.lifecycle
	count := int(math.Ceil(float64(target.units) / launch.Weight))

	instances, err := h.compute.RunInstances(ctx, cfg, count)
	if err != nil {
		return fail("LaunchError", cerrors.Message(err))
	}

	group := fleetInstanceXML{
		Launch: launch, InstanceType: launch.InstanceType, Lifecycle: target.lifecycle,
		SubnetID: launch.SubnetID, Zone: launch.Zone, ZoneID: launch.ZoneID,
		IDs: make([]string, len(instances)),
	}
	for i := range instances {
		group.IDs[i] = instances[i].ID
	}

	return group, nil
}
