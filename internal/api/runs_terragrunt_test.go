package api

import (
	"encoding/json"
	"testing"
)

func TestTerragruntOf(t *testing.T) {
	const summary = `{"phase":"planned","summary":{"units":[],"add":1,"change":0,"destroy":0}}`
	const resumed = `{"phase":"awaiting_approval"}`
	tests := []struct {
		name   string
		result string
		resume string
		want   string
	}{
		{name: "the result's block wins over the checkpoint's", result: `{"terragrunt":` + summary + `}`, resume: `{"terragrunt":` + resumed + `}`, want: summary},
		{name: "the checkpoint's block is used while the leg runs", result: "", resume: `{"terragrunt":` + resumed + `}`, want: resumed},
		{name: "a result without the block falls back to the checkpoint's", result: `{"other":1}`, resume: `{"terragrunt":` + resumed + `}`, want: resumed},
		{name: "other keys never leak", result: `{"rollout":{"status":"x"},"outputs":{"a":"b"}}`, resume: `{"ssm":1}`, want: ""},
		{name: "a null block is no block", result: `{"terragrunt":null}`, resume: "", want: ""},
		{name: "garbage gives nothing", result: `not json`, resume: `[1,`, want: ""},
		{name: "no documents give nothing", result: "", resume: "", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := terragruntOf([]byte(tc.result), []byte(tc.resume))
			if tc.want == "" {
				if got != nil {
					t.Fatalf("terragruntOf() = %s, want nil", got)
				}
				return
			}
			if string(got) != tc.want {
				t.Fatalf("terragruntOf() = %s, want %s", got, tc.want)
			}
			if !json.Valid(got) {
				t.Fatalf("terragruntOf() returned invalid JSON %s", got)
			}
		})
	}
}
