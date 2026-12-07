package engine

import (
	"context"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

// RequiresUnmet is one requires entry that is not met. Header is the sentence
// that opens it, for example "This run needs deploy-backends to have succeeded
// in staging first (requires):", and Items are the reasons, one per service,
// for example "api 1.4.2: no run of deploy-backends in staging has deployed
// it". For same_version: false, Header is the whole sentence and Items is empty.
type RequiresUnmet struct {
	Entry  int
	Header string
	Items  []string
}

// RequiresError is the refusal of a run by the requires entries of its job.
type RequiresError struct{ Unmet []RequiresUnmet }

// Lines lists, for each unmet entry, its Header and then each Item verbatim.
func (e *RequiresError) Lines() []string {
	var lines []string
	for _, unmet := range e.Unmet {
		lines = append(lines, unmet.Header)
		lines = append(lines, unmet.Items...)
	}
	return lines
}

func (e *RequiresError) Error() string { return strings.Join(e.Lines(), "; ") }

// RequiresAnnotation is what the versions listing of a job shows about its
// requires entries: Notes (one sentence per applying same_version entry, for
// example "Only versions that deploy-backends finished in staging can run
// here.") and, by service and then tag, the verdict. Verdicts is nil when no
// entry with same_version: true applies to the environment.
type RequiresAnnotation struct {
	Notes    []string
	Verdicts map[string]map[string]versions.RequiresVerdict
}

// RequiresVerdicts works out, for the tags of each service in tags, whether a
// run of job in envName could deploy it under job's requires entries, with one
// query for the whole job. Stub: implemented by the requires backend.
func (e *Engine) RequiresVerdicts(ctx context.Context, db store.DBTX, job spec.Job, jobSourceID int64, envName string, inventory spec.Inventory, tags map[string][]string) (RequiresAnnotation, error) {
	return RequiresAnnotation{}, nil
}
