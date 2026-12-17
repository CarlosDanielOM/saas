package raidsessions

import (
	"bytes"
	"testing"

	"dimacron/internal/core"
)

func TestDryRunWithoutProviders(t *testing.T) {
	var output bytes.Buffer
	env := &core.Env{Args: []string{"--once", "--dry-run"}, Stdout: &output}
	if err := Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	if output.String() != `{"worker":"raid-sessions","batchSize":200}`+"\n" {
		t.Fatalf("unexpected dry run %q", output.String())
	}
}
