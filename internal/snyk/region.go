package snyk

import "fmt"

// Regions of a Snyk tenant. The connection stores one of these.
const (
	RegionUS = "us"
	RegionEU = "eu"
	RegionAU = "au"
)

// Regions lists the regions an administrator may choose, in display order.
var Regions = []string{RegionUS, RegionEU, RegionAU}

// regionBases are the API base addresses (without /rest or /v1).
var regionBases = map[string]string{
	RegionUS: "https://api.snyk.io",
	RegionEU: "https://api.eu.snyk.io",
	RegionAU: "https://api.au.snyk.io",
}

// BaseURL returns the API base address of region, without a trailing slash.
func BaseURL(region string) (string, error) {
	base, ok := regionBases[region]
	if !ok {
		return "", fmt.Errorf("snyk: unknown region %q (use us, eu or au)", region)
	}
	return base, nil
}
