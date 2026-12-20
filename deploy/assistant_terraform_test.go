package deploy

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	assistantTerraform = "terraform/example/assistant.tf"
	variablesTerraform = "terraform/example/variables.tf"
)

// hclBlock is a top-level block of a Terraform file: its header and its body.
type hclBlock struct {
	header string
	body   string
}

// topLevelBlocks splits a Terraform file at its top-level blocks. It relies on
// the formatting terraform fmt enforces: a block ends with a "}" in column 0.
func topLevelBlocks(text string) []hclBlock {
	var blocks []hclBlock
	var current []string
	for _, line := range strings.Split(text, "\n") {
		if len(current) == 0 {
			if strings.HasSuffix(strings.TrimSpace(line), "{") && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, " ") {
				current = []string{line}
			}
			continue
		}
		current = append(current, line)
		if line == "}" {
			blocks = append(blocks, hclBlock{header: current[0], body: strings.Join(current, "\n")})
			current = nil
		}
	}
	return blocks
}

func assistantBlocks(t *testing.T, kind string) []hclBlock {
	t.Helper()
	var out []hclBlock
	for _, block := range topLevelBlocks(readFile(t, assistantTerraform)) {
		if strings.HasPrefix(block.header, kind+" ") {
			out = append(out, block)
		}
	}
	return out
}

func assistantBlock(t *testing.T, header string) hclBlock {
	t.Helper()
	for _, block := range topLevelBlocks(readFile(t, assistantTerraform)) {
		if block.header == header {
			return block
		}
	}
	t.Fatalf("%s has no block %q", assistantTerraform, header)
	return hclBlock{}
}

func variableBlock(t *testing.T, name string) string {
	t.Helper()
	for _, block := range topLevelBlocks(readFile(t, variablesTerraform)) {
		if block.header == `variable "`+name+`" {` {
			return block.body
		}
	}
	t.Fatalf("%s has no variable %q", variablesTerraform, name)
	return ""
}

func TestAssistantTerraformIsOffByDefault(t *testing.T) {
	if !regexp.MustCompile(`default\s*=\s*false`).MatchString(variableBlock(t, "assistant_enabled")) {
		t.Error("assistant_enabled must default to false")
	}
	blocks := topLevelBlocks(readFile(t, assistantTerraform))
	gated := 0
	for _, block := range blocks {
		if !strings.HasPrefix(block.header, "resource ") && !strings.HasPrefix(block.header, "data ") {
			continue
		}
		gated++
		if !regexp.MustCompile(`(?m)^  (count|for_each)\s*=.*var\.assistant_enabled`).MatchString(block.body) {
			t.Errorf("%s is not gated on var.assistant_enabled", block.header)
		}
	}
	if gated == 0 {
		t.Fatalf("%s holds no resource", assistantTerraform)
	}
}

func TestAssistantTaskRoleAllowsOnlyBedrockInvokeAndItsSecrets(t *testing.T) {
	text := readFile(t, assistantTerraform)
	policy := assistantBlock(t, `data "aws_iam_policy_document" "assistant_task" {`).body

	actions := regexp.MustCompile(`"((?:bedrock|secretsmanager|pricing)[^"]*)"`).FindAllStringSubmatch(policy, -1)
	var got []string
	for _, match := range actions {
		got = append(got, match[1])
	}
	// The in-region models, the opt-in global profiles of the same models, the secrets, and the public price list.
	want := []string{"bedrock:InvokeModel", "bedrock:InvokeModelWithResponseStream",
		"bedrock:InvokeModel", "bedrock:InvokeModelWithResponseStream", "secretsmanager:GetSecretValue", "pricing:GetProducts"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("the task role's actions = %v, want exactly %v", got, want)
	}
	if n := regexp.MustCompile(`(?m)^\s*(dynamic "statement"|statement) \{`).FindAllString(policy, -1); len(n) != 4 {
		t.Errorf("the task role has %d statements, want 4", len(n))
	}
	// pricing:GetProducts has no resource-level permissions, so its statement is the one place "*" may appear.
	if n := len(regexp.MustCompile(`"\*"`).FindAllString(policy, -1)); n != 1 {
		t.Errorf(`the task role's policy has %d "*" resources, want exactly 1 (pricing:GetProducts)`, n)
	}
	pricing := regexp.MustCompile(`(?s)statement \{[^{}]*?"pricing:GetProducts"[^{}]*?\}`).FindString(policy)
	if pricing == "" || !regexp.MustCompile(`actions\s*=\s*\["pricing:GetProducts"\]`).MatchString(pricing) ||
		!regexp.MustCompile(`resources\s*=\s*\["\*"\]`).MatchString(pricing) {
		t.Errorf("the one \"*\" must be the resource of a statement whose only action is pricing:GetProducts; found %q", pricing)
	}
	if !strings.Contains(policy, `arn:${local.partition}:bedrock:${var.region}::foundation-model/${id}`) {
		t.Error("the Bedrock resource is not built from the deployment's region and ::foundation-model/<id>")
	}
	if !strings.Contains(policy, `secret:${var.assistant_secrets_prefix}*`) {
		t.Error("the secrets resource is not limited to var.assistant_secrets_prefix")
	}
	// Inference profiles appear only in the statement gated on assistant_bedrock_global_profiles, and only the
	// global one, named in the deployment's region.
	profiles := regexp.MustCompile(`inference-profile/[^"]*`).FindAllString(policy, -1)
	if len(profiles) != 1 || profiles[0] != "inference-profile/global.${id}" {
		t.Errorf("the task role's inference profiles = %v, want only inference-profile/global.${id}", profiles)
	}
	if !regexp.MustCompile(`for_each\s*=\s*var\.assistant_bedrock_global_profiles && `).MatchString(policy) {
		t.Error("the global profile statement is not gated on var.assistant_bedrock_global_profiles")
	}
	if !regexp.MustCompile(`default\s*=\s*false`).MatchString(variableBlock(t, "assistant_bedrock_global_profiles")) {
		t.Error("assistant_bedrock_global_profiles must default to false")
	}
	if strings.Count(text, "inference-profile") != 1 {
		t.Errorf("%s names inference-profile outside the global profile statement", assistantTerraform)
	}
	for _, word := range []string{"sts:AssumeRole", "s3:", "kms:", "ecs:"} {
		// The trust policy of the shared tasks_trust document lives in iam.tf, not here.
		if strings.Contains(text, word) {
			t.Errorf("%s mentions %q", assistantTerraform, word)
		}
	}
}

func TestAssistantModelIdsAreValidated(t *testing.T) {
	body := variableBlock(t, "assistant_bedrock_model_ids")
	for _, want := range []string{`startswith(id, "anthropic.")`, `":"`, `"/"`} {
		if !strings.Contains(body, want) {
			t.Errorf("assistant_bedrock_model_ids validation lacks %s", want)
		}
	}
	if !regexp.MustCompile(`default\s*=\s*\[\]`).MatchString(body) {
		t.Error("assistant_bedrock_model_ids must default to []")
	}
	prefix := variableBlock(t, "assistant_secrets_prefix")
	if !strings.Contains(prefix, `"yumdrake/assistant/"`) || !strings.Contains(prefix, `endswith(var.assistant_secrets_prefix, "/")`) {
		t.Error("assistant_secrets_prefix must default to yumdrake/assistant/ and end in /")
	}
}

func TestAssistantExecutionRoleReadsOnlyItsTwoSecrets(t *testing.T) {
	policy := assistantBlock(t, `data "aws_iam_policy_document" "assistant_execution" {`).body
	secrets := regexp.MustCompile(`aws_secretsmanager_secret\.service\["([^"]+)"\]`).FindAllStringSubmatch(policy, -1)
	var got []string
	for _, match := range secrets {
		got = append(got, match[1])
	}
	if strings.Join(got, ",") != "assistant-database,assistant-shared-key" {
		t.Errorf("the execution role reads %v, want assistant-database and assistant-shared-key", got)
	}
	for _, word := range []string{"master_user_secret", "bedrock", `"*"`} {
		if strings.Contains(policy, word) {
			t.Errorf("the execution role's policy mentions %q", word)
		}
	}
	if strings.Count(policy, "secretsmanager:GetSecretValue") != 1 {
		t.Error("the execution role must have one secretsmanager:GetSecretValue statement")
	}
}

func TestAssistantSecurityGroupRules(t *testing.T) {
	var ingress, egress []string
	for _, kind := range []string{"aws_vpc_security_group_ingress_rule", "aws_vpc_security_group_egress_rule"} {
		for _, block := range assistantBlocks(t, "resource") {
			if !strings.Contains(block.header, `"`+kind+`"`) {
				continue
			}
			if !strings.Contains(block.body, "security_group_id            = aws_security_group.assistant[0].id") &&
				!strings.Contains(block.body, "security_group_id = aws_security_group.assistant[0].id") {
				continue
			}
			port := regexp.MustCompile(`from_port\s*=\s*(\d+)`).FindStringSubmatch(block.body)
			peer := regexp.MustCompile(`(referenced_security_group_id|cidr_ipv4)\s*=\s*(\S+)`).FindStringSubmatch(block.body)
			if port == nil || peer == nil {
				t.Fatalf("%s has no port or peer", block.header)
			}
			entry := port[1] + ">" + peer[2]
			if kind == "aws_vpc_security_group_ingress_rule" {
				ingress = append(ingress, entry)
			} else {
				egress = append(egress, entry)
			}
		}
	}
	if strings.Join(ingress, ",") != "8090>aws_security_group.orchestrator.id" {
		t.Errorf("assistant ingress = %v, want 8090 from the orchestrator's group only", ingress)
	}
	wantEgress := map[string]bool{
		`443>"0.0.0.0/0"`: true, "5432>aws_security_group.database.id": true, "8080>aws_security_group.orchestrator.id": true,
	}
	if len(egress) != len(wantEgress) {
		t.Errorf("assistant egress = %v, want exactly 443, 5432 and 8080", egress)
	}
	for _, entry := range egress {
		if !wantEgress[entry] {
			t.Errorf("unexpected assistant egress rule %s", entry)
		}
	}
}

func TestAssistantHasNoLoadBalancer(t *testing.T) {
	text := readFile(t, assistantTerraform)
	for _, word := range []string{"load_balancer", "aws_lb", "target_group"} {
		if strings.Contains(text, word) {
			t.Errorf("%s mentions %q: the assistant is reached over Service Connect only", assistantTerraform, word)
		}
	}
}

func TestTerraformNamesAreLowercaseWithHyphens(t *testing.T) {
	text := readFile(t, assistantTerraform)
	for _, match := range regexp.MustCompile(`(?m)^\s+(?:name|family)\s+=\s*"([^"$]*)`).FindAllStringSubmatch(text, -1) {
		if match[1] != strings.ToLower(match[1]) || strings.Contains(match[1], "_") {
			t.Errorf("name %q is not lowercase with hyphens", match[1])
		}
	}
	for _, match := range regexp.MustCompile(`\$\{local\.name\}-([^"$]*)`).FindAllStringSubmatch(text, -1) {
		if match[1] != strings.ToLower(match[1]) || strings.Contains(match[1], "_") {
			t.Errorf("name suffix %q is not lowercase with hyphens", match[1])
		}
	}
}

// The existing invariant of TestTerraformOnlyTheMigrateTaskReadsTheMasterSecret,
// checked again with the assistant's file present: nothing of the assistant's
// names the RDS master secret.
func TestOnlyTheMigrateTaskStillReadsTheMasterSecret(t *testing.T) {
	if strings.Contains(readFile(t, assistantTerraform), "master_user_secret") {
		t.Errorf("%s names the master secret", assistantTerraform)
	}
	TestTerraformOnlyTheMigrateTaskReadsTheMasterSecret(t)
}

// The Bedrock SDK reads AWS_BEARER_TOKEN_BEDROCK ahead of SigV4, so no shipped
// deployment file may set it: Bedrock calls would bypass the task role.
func TestNoDeploymentFileSetsBedrockBearerToken(t *testing.T) {
	files := []string{"../compose.yaml"}
	for _, pattern := range []string{"terraform/example/*.tf", "compose/*.yaml"} {
		matches, err := filepath.Glob(filepath.FromSlash(pattern))
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		if len(matches) == 0 {
			t.Fatalf("%s matches no files", pattern)
		}
		for _, match := range matches {
			files = append(files, filepath.ToSlash(match))
		}
	}
	for _, file := range files {
		if strings.Contains(readFile(t, file), "AWS_BEARER_TOKEN_BEDROCK") {
			t.Errorf("%s sets AWS_BEARER_TOKEN_BEDROCK", file)
		}
	}
}
