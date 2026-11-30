package manifest

import "testing"

func restoreManifest(putBack int) Manifest {
	return Manifest{Environment: "prod", AWSAccount: "1", Services: []Service{{Name: "web", Steps: []StepPlan{{
		Name: "restore-publish-publish", Use: "restore-publish", To: "s3://b/live/", ToAccount: "2",
		Restore: &RestorePublish{
			SourceRun: 7, SourceStep: "publish", Bucket: "b", Prefix: "live/", ArchiveKey: "k", ArchiveSHA256: "s", PlanKey: "p", PlanSHA256: "q",
			PutBack: putBack, LeftAlone: 1, Left: []LeftAlone{{Key: "a.html", Reason: "changed since run #7"}},
		},
	}}}}}
}

func TestWhatARestorePlanSawOfTheLivePrefixIsNotPartOfTheIdentity(t *testing.T) {
	if Identity(restoreManifest(3)) != Identity(restoreManifest(9)) {
		t.Error("a change of the live prefix changed the identity")
	}
	other := restoreManifest(3)
	other.Services[0].Steps[0].Restore.ArchiveKey = "another"
	if Identity(other) == Identity(restoreManifest(3)) {
		t.Error("another saved copy must be another identity")
	}
}

func TestRedactedDropsTheKeysOfTheSavedCopies(t *testing.T) {
	m := restoreManifest(3)
	got := m.Redacted().Services[0].Steps[0].Restore
	if got.ArchiveKey != "" || got.PlanKey != "" || got.ArchiveSHA256 != "" || got.PlanSHA256 != "" || got.PutBack != 3 {
		t.Errorf("redacted = %+v", got)
	}
	if m.Services[0].Steps[0].Restore.ArchiveKey != "k" {
		t.Error("Redacted changed its receiver")
	}
}
