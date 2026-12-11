package deploy

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	observabilityOverlay = "compose/compose.observability.yaml"
	ecsMetricsTerraform  = "terraform/example/ecs.tf"
	networkTerraform     = "terraform/example/network.tf"
)

type overlayService struct {
	Image       string   `yaml:"image"`
	Ports       []any    `yaml:"ports"`
	ReadOnly    bool     `yaml:"read_only"`
	CapDrop     []string `yaml:"cap_drop"`
	SecurityOpt []string `yaml:"security_opt"`
	Deploy      struct {
		Resources struct {
			Limits struct {
				CPUs   string `yaml:"cpus"`
				Memory string `yaml:"memory"`
			} `yaml:"limits"`
		} `yaml:"resources"`
	} `yaml:"deploy"`
}

type overlayDoc struct {
	Services map[string]overlayService `yaml:"services"`
}

func loadOverlay(t *testing.T) overlayDoc {
	t.Helper()
	var doc overlayDoc
	if err := yaml.Unmarshal([]byte(readFile(t, observabilityOverlay)), &doc); err != nil {
		t.Fatalf("parse %s: %v", observabilityOverlay, err)
	}
	if len(doc.Services) == 0 {
		t.Fatalf("%s declares no services", observabilityOverlay)
	}
	return doc
}

func TestObservabilityOverlayPinsItsImages(t *testing.T) {
	for name, svc := range loadOverlay(t).Services {
		if svc.Image == "" {
			continue
		}
		_, tag, found := strings.Cut(svc.Image, ":")
		if !found || tag == "" || tag == "latest" {
			t.Errorf("service %s image %q must carry a pinned tag, not latest", name, svc.Image)
		}
	}
}

func TestObservabilityOverlayPublishesOnlyOnLoopback(t *testing.T) {
	for name, svc := range loadOverlay(t).Services {
		for _, port := range svc.Ports {
			mapping := fmt.Sprint(port)
			if !strings.HasPrefix(mapping, "127.0.0.1:") {
				t.Errorf("service %s publishes %q; every published port must bind 127.0.0.1", name, mapping)
			}
			if strings.Contains(mapping, "9464") || strings.Contains(mapping, "4318") {
				t.Errorf("service %s publishes %q; the metrics and OTLP ports are never published", name, mapping)
			}
		}
	}
}

func TestObservabilityOverlayServicesAreHardened(t *testing.T) {
	doc := loadOverlay(t)
	for _, name := range []string{"otel-collector", "prometheus"} {
		svc, ok := doc.Services[name]
		if !ok {
			t.Fatalf("%s has no %s service", observabilityOverlay, name)
		}
		if !svc.ReadOnly {
			t.Errorf("service %s must set read_only: true", name)
		}
		if !contains(svc.CapDrop, "ALL") {
			t.Errorf("service %s must drop ALL capabilities, has %v", name, svc.CapDrop)
		}
		if !contains(svc.SecurityOpt, "no-new-privileges:true") {
			t.Errorf("service %s must set no-new-privileges:true, has %v", name, svc.SecurityOpt)
		}
		if svc.Deploy.Resources.Limits.CPUs == "" || svc.Deploy.Resources.Limits.Memory == "" {
			t.Errorf("service %s must set cpu and memory limits", name)
		}
	}
}

func TestComposeDoesNotPublishTheMetricsPort(t *testing.T) {
	if strings.Contains(readFile(t, composeFile), "9464") {
		t.Errorf("%s mentions port 9464; the metrics listener is never published by the base file", composeFile)
	}
}

var ingressRuleBlock = regexp.MustCompile(`(?ms)^resource "aws_vpc_security_group_ingress_rule" "[^"]+" \{.*?^\}`)

func TestTerraformMetricsPortOpensOnlyToTheNamedGroup(t *testing.T) {
	ecs := readFile(t, ecsMetricsTerraform)
	if !strings.Contains(ecs, "containerPort = 9464") || !strings.Contains(ecs, `"prometheus"`) {
		t.Errorf("%s must map container port 9464 only when metrics_mode has prometheus", ecsMetricsTerraform)
	}

	var rules []string
	for _, block := range ingressRuleBlock.FindAllString(readFile(t, networkTerraform), -1) {
		if strings.Contains(block, "9464") {
			rules = append(rules, block)
		}
	}
	if len(rules) != 1 {
		t.Fatalf("%s must hold exactly one ingress rule for 9464, found %d", networkTerraform, len(rules))
	}
	rule := rules[0]
	if !strings.Contains(rule, "referenced_security_group_id") || !strings.Contains(rule, "metrics_scrape_security_group_id") {
		t.Errorf("the 9464 ingress rule must allow only the metrics_scrape_security_group_id group")
	}
	if strings.Contains(rule, "cidr_ipv4") || strings.Contains(rule, "cidr_ipv6") {
		t.Errorf("the 9464 ingress rule must not use a CIDR")
	}
	if !strings.Contains(rule, "count") {
		t.Errorf("the 9464 ingress rule must be conditional on the variables")
	}
}

var egressRuleBlock = regexp.MustCompile(`(?ms)^resource "aws_vpc_security_group_egress_rule" "[^"]+" \{.*?^\}`)

func TestTerraformOtlpEgressExistsOnlyWithAnEndpoint(t *testing.T) {
	var rules []string
	for _, block := range egressRuleBlock.FindAllString(readFile(t, networkTerraform), -1) {
		if strings.Contains(block, "var.otlp_port") {
			rules = append(rules, block)
		}
	}
	if len(rules) != 2 {
		t.Fatalf("%s must hold one OTLP egress rule for the orchestrator and one for the runner, found %d", networkTerraform, len(rules))
	}
	for _, rule := range rules {
		if !strings.Contains(rule, "for_each") || !strings.Contains(rule, `var.otlp_endpoint == ""`) || !strings.Contains(rule, "var.otlp_egress_cidr_blocks") {
			t.Errorf("an OTLP egress rule must exist only when otlp_endpoint is set, one per otlp_egress_cidr_blocks entry:\n%s", rule)
		}
		if strings.Contains(rule, "0.0.0.0/0") {
			t.Errorf("an OTLP egress rule must take its destination from otlp_egress_cidr_blocks, not 0.0.0.0/0")
		}
	}
	vars := readFile(t, "terraform/example/variables.tf")
	for _, want := range []string{`variable "otlp_port"`, `variable "otlp_egress_cidr_blocks"`, "default     = 4318"} {
		if !strings.Contains(vars, want) {
			t.Errorf("variables.tf lacks %q", want)
		}
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestObservabilityVariablesAreValidatedLikeTheApp(t *testing.T) {
	mode := variableBlock(t, "metrics_mode")
	if !strings.Contains(mode, `""`) {
		t.Errorf("metrics_mode must accept the empty string (metrics off)")
	}
	if !strings.Contains(mode, "distinct(") {
		t.Errorf("metrics_mode must refuse a repeated entry, as the app does")
	}
	if cidrs := variableBlock(t, "otlp_egress_cidr_blocks"); !strings.Contains(cidrs, "cidrhost(") || !strings.Contains(cidrs, "validation") {
		t.Errorf("otlp_egress_cidr_blocks must validate every entry as a CIDR block")
	}
}
