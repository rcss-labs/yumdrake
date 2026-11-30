package resolve_test

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// A max_objects above what a plan can list could never be checked.
func TestTheLargestMaxObjectsIsWhatAListingCanHandle(t *testing.T) {
	if spec.MaxMaxObjects != resolve.MaxListedObjects {
		t.Errorf("spec.MaxMaxObjects = %d, resolve.MaxListedObjects = %d", spec.MaxMaxObjects, resolve.MaxListedObjects)
	}
}
