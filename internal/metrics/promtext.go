package metrics

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

var (
	metricNamePattern = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	labelNamePattern  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	helpEscaper       = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
	labelEscaper      = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
)

// WriteText writes families in the Prometheus text exposition format (0.0.4).
// Everything is rendered before the first write, so a refused input writes
// nothing.
func WriteText(w io.Writer, families []Family) error {
	var out bytes.Buffer
	names := make(map[string]bool, len(families))
	for _, family := range families {
		if err := checkFamily(family); err != nil {
			return fmt.Errorf("metrics: family %s: %w", family.Name, err)
		}
		if names[family.Name] {
			return fmt.Errorf("metrics: family %s: name given twice", family.Name)
		}
		names[family.Name] = true
		if len(family.Series) == 0 && len(family.Histograms) == 0 {
			continue
		}
		writeFamily(&out, family)
	}
	_, err := w.Write(out.Bytes())
	return err
}

func checkFamily(f Family) error {
	if !metricNamePattern.MatchString(f.Name) {
		return fmt.Errorf("invalid metric name %q", f.Name)
	}
	switch f.Kind {
	case PromGauge, PromCounter:
		if len(f.Histograms) > 0 {
			return fmt.Errorf("a %s cannot hold histograms", f.Kind)
		}
		seen := make(map[string]bool, len(f.Series))
		for _, s := range f.Series {
			if err := checkLabels(s.Labels); err != nil {
				return err
			}
			key := renderLabels(s.Labels)
			if seen[key] {
				return fmt.Errorf("two series have the labels %s", key)
			}
			seen[key] = true
		}
	case PromHistogram:
		if len(f.Series) > 0 {
			return fmt.Errorf("a histogram cannot hold plain series")
		}
		seen := make(map[string]bool, len(f.Histograms))
		for _, h := range f.Histograms {
			if err := checkHistogram(h); err != nil {
				return err
			}
			key := renderLabels(h.Labels)
			if seen[key] {
				return fmt.Errorf("two histograms have the labels %s", key)
			}
			seen[key] = true
		}
	default:
		return fmt.Errorf("unknown kind %q", f.Kind)
	}
	return nil
}

func checkHistogram(h Histogram) error {
	if err := checkLabels(h.Labels); err != nil {
		return err
	}
	for _, l := range h.Labels {
		if l.Name == "le" {
			return fmt.Errorf(`a histogram cannot have the label "le"`)
		}
	}
	if len(h.Counts) != len(h.Bounds)+1 {
		return fmt.Errorf("%d counts for %d bounds; want one more count than bounds", len(h.Counts), len(h.Bounds))
	}
	for i := 1; i < len(h.Bounds); i++ {
		if h.Bounds[i] <= h.Bounds[i-1] {
			return fmt.Errorf("bounds are not strictly ascending at %s", formatValue(h.Bounds[i]))
		}
	}
	return nil
}

func checkLabels(labels []Label) error {
	for _, l := range labels {
		if !labelNamePattern.MatchString(l.Name) || strings.HasPrefix(l.Name, "__") {
			return fmt.Errorf("invalid label name %q", l.Name)
		}
	}
	return nil
}

func writeFamily(out *bytes.Buffer, f Family) {
	fmt.Fprintf(out, "# HELP %s %s\n", f.Name, helpEscaper.Replace(f.Help))
	fmt.Fprintf(out, "# TYPE %s %s\n", f.Name, f.Kind)
	if f.Kind == PromHistogram {
		for _, h := range f.Histograms {
			writeHistogram(out, f.Name, h)
		}
		return
	}
	for _, s := range f.Series {
		fmt.Fprintf(out, "%s%s %s\n", f.Name, renderLabels(s.Labels), formatValue(s.Value))
	}
}

func writeHistogram(out *bytes.Buffer, name string, h Histogram) {
	var cumulative uint64
	for i, bound := range h.Bounds {
		cumulative += h.Counts[i]
		fmt.Fprintf(out, "%s_bucket%s %d\n", name, renderLabels(h.Labels, Label{"le", formatValue(bound)}), cumulative)
	}
	cumulative += h.Counts[len(h.Bounds)]
	fmt.Fprintf(out, "%s_bucket%s %d\n", name, renderLabels(h.Labels, Label{"le", "+Inf"}), cumulative)
	fmt.Fprintf(out, "%s_sum%s %s\n", name, renderLabels(h.Labels), formatValue(h.Sum))
	fmt.Fprintf(out, "%s_count%s %d\n", name, renderLabels(h.Labels), cumulative)
}

// renderLabels writes the labels in order, then the extra ones, leaving out
// a label whose value is empty. It returns "" when none is left.
func renderLabels(labels []Label, extra ...Label) string {
	all := append(append([]Label{}, labels...), extra...)
	var parts []string
	for _, l := range all {
		if l.Value == "" {
			continue
		}
		parts = append(parts, l.Name+`="`+labelEscaper.Replace(l.Value)+`"`)
	}
	if len(parts) == 0 {
		return ""
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func formatValue(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}
