package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/asc/sax/internal/agentimage"
)

// ImageRule (--allow-preset image) allows the hosts of the presets the
// image's label lists (io.sax.image.presets, which sax cm image sets): the
// network its tools need. Run reads it from the image; a policy change
// can't, so it refuses it.
const ImageRule = "@image"

// imagePresets is what image's presets label lists, each a known preset.
func imagePresets(ctx context.Context, e Engine, image string) ([]string, error) {
	res, err := e.ImageInspect(ctx, image)
	if err != nil {
		return nil, fmt.Errorf("read %s's labels: %w", image, err)
	}
	var label string
	if res.Config != nil {
		label = res.Config.Labels[agentimage.PresetsLabel]
	}
	if strings.TrimSpace(label) == "" {
		return nil, fmt.Errorf("%s has no %s label (sax cm image builds set it): name its presets with --allow-preset", image, agentimage.PresetsLabel)
	}
	var presets []string
	for _, p := range strings.Split(label, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		// the label is the image's say: it may only name presets sax has,
		// never hosts or *
		if _, ok := Presets[p]; !ok {
			return nil, fmt.Errorf("%s's %s label names %q, which isn't a preset (there are %s)", image, agentimage.PresetsLabel, p, PresetNames())
		}
		presets = append(presets, p)
	}
	return presets, nil
}

// withImagePresets replaces ImageRule in rules (expanded) with the hosts
// of image's presets.
func withImagePresets(ctx context.Context, e Engine, image string, rules []string) ([]string, error) {
	i := slices.Index(rules, ImageRule)
	if i < 0 {
		return rules, nil
	}
	presets, err := imagePresets(ctx, e, image)
	if err != nil {
		return nil, err
	}
	rest := slices.Delete(slices.Clone(rules), i, i+1)
	return ExpandRules(append(rest, PresetRules([]string{strings.Join(presets, ",")})...))
}

// errImageRuleInPolicy is a policy change naming the image's presets.
var errImageRuleInPolicy = errors.New("@image is read from the image when the sandbox starts: name the presets (--allow-preset npm,pypi) instead")
