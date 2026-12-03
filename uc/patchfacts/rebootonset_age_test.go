package patchfacts

import (
	"reflect"
	"testing"
	"time"
)

// pendingNode is the captured node with a reboot pending since flagged.
func pendingNode(t *testing.T, flagged time.Time) *fakeNode {
	t.Helper()
	node := capturedNode(t)
	node.modTimes[pathRebootRequired] = flagged
	node.files[pathRebootRequired] = "*** System restart required ***\n"
	node.files[pathRebootRequiredPkg] = "linux-image-6.8.0-148-generic\n"
	return node
}

func collectWith(t *testing.T, c *Collector) Record {
	t.Helper()
	rec, err := c.Collect(Options{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return rec
}

func wantOnset(t *testing.T, rec Record, want time.Time) {
	t.Helper()
	if !rec.RebootRequired {
		t.Error("RebootRequired = false, want true")
	}
	if rec.RebootRequiredSince == nil {
		t.Fatalf("RebootRequiredSince = nil, want %v (field errors %v)", want, rec.FieldErrors)
	}
	if !rec.RebootRequiredSince.Equal(want) {
		t.Errorf("RebootRequiredSince = %v, want %v", rec.RebootRequiredSince, want)
	}
}

var (
	onsetT1 = time.Date(2026, 11, 1, 8, 0, 0, 123456789, time.UTC)
	onsetT2 = onsetT1.Add(72 * time.Hour)
	onsetT3 = onsetT1.Add(240 * time.Hour)
)

// A later package run rewrites the reboot-required flag. The reboot has been
// pending since the first time, so the onset must not move.
func TestALaterWriteOfTheFlagDoesNotMoveTheOnset(t *testing.T) {
	node := pendingNode(t, onsetT1)
	c := node.collector()

	wantOnset(t, collectWith(t, c), onsetT1)

	node.modTimes[pathRebootRequired] = onsetT2
	wantOnset(t, collectWith(t, c), onsetT1)
}

// The type of every record field is part of the wire contract, as its name is.
// The onset rule adds, renames and retypes nothing.
func TestTheRecordFieldNamesAndTypesAreUnchanged(t *testing.T) {
	want := []string{
		"collectedAt time.Time",
		"runningKernel string",
		"installedKernels []string",
		"newestInstalledKernel string",
		"rebootRequired bool",
		"rebootRequiredSince *time.Time",
		"rebootTriggerPackages []string",
		"securityUpdateCount *int",
		"securityUpdatePackages []string",
		"securityUpdatesStale bool",
		"packageMetadataAgeSeconds *int64",
		"packageMetadataSource string",
		"lastPackageRunAt *time.Time",
		"bootTime *time.Time",
		"automaticUpdateUnitState string",
		"autoUpdateCapability int",
		"autoUpdatePolicyPresent,omitempty *bool",
		"autoUpdatePolicyVersion *int",
		"kernelPackagesExcluded *bool",
		"gpuPresence string",
		"lastUnattendedRunAt *time.Time",
		"lastUnattendedRunResult *string",
		"automaticUpdatesBeforeInstall *string",
		"heldPackages []patchfacts.HeldPackage",
		"fieldErrors map[string]string",
	}
	record := reflect.TypeOf(Record{})
	got := make([]string, 0, record.NumField())
	for i := 0; i < record.NumField(); i++ {
		f := record.Field(i)
		got = append(got, f.Tag.Get("json")+" "+f.Type.String())
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("record fields = %q, want %q", got, want)
	}
}
