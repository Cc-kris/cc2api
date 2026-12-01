package service

import (
	"math"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Imagine's supported ratios, as listed in the xAI image generation docs.
var grokImagineAspectRatios = [...]struct {
	label string
	ratio float64
}{
	{"1:1", 1}, {"16:9", 16.0 / 9}, {"9:16", 9.0 / 16},
	{"4:3", 4.0 / 3}, {"3:4", 3.0 / 4}, {"3:2", 3.0 / 2}, {"2:3", 2.0 / 3},
	{"2:1", 2}, {"1:2", .5}, {"19.5:9", 19.5 / 9}, {"9:19.5", 9.0 / 19.5},
	{"20:9", 20.0 / 9}, {"9:20", 9.0 / 20},
}

// applyGrokImagineImageGeometry translates OpenAI-style size into the upstream
// image fields. Explicit nonempty geometry wins. Leave unrecognized explicit
// values for the provider to validate, rather than silently overriding them.
func applyGrokImagineImageGeometry(body []byte) ([]byte, error) {
	size := gjson.GetBytes(body, "size")
	explicit := gjson.GetBytes(body, "resolution")
	explicitText := strings.TrimSpace(explicit.String())
	resolution := ""
	switch normalized := strings.ToLower(explicitText); normalized {
	case "1k", "2k":
		if explicit.String() != normalized {
			resolution = normalized
		}
	case "":
		if tier, ok := ClassifyImageBillingTier(size.String()); ok {
			resolution = "2k"
			if tier == ImageBillingSize1K {
				resolution = "1k"
			}
		}
	}
	var err error
	if resolution != "" {
		body, err = sjson.SetBytes(body, "resolution", resolution)
		if err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(gjson.GetBytes(body, "aspect_ratio").String()) == "" {
		if aspect := grokImagineAspectRatioFromSize(size.String()); aspect != "" {
			body, err = sjson.SetBytes(body, "aspect_ratio", aspect)
			if err != nil {
				return nil, err
			}
		}
	}
	if size.Exists() {
		return sjson.DeleteBytes(body, "size")
	}
	return body, nil
}

func grokImagineAspectRatioFromSize(size string) string {
	width, height, ok := parseImageBillingDimensions(strings.TrimSpace(size))
	if !ok {
		return ""
	}
	ratio := float64(width) / float64(height)
	label, best := "", math.MaxFloat64
	for _, candidate := range grokImagineAspectRatios {
		if delta := math.Abs(ratio - candidate.ratio); delta < best {
			label, best = candidate.label, delta
		}
	}
	return label
}
