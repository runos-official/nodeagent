package install

import (
	"errors"
	"slices"
	"testing"

	pb "github.com/runos-official/nodeagent/l2sec"
)

// beforeCommands runs after a successful fetch and before the first command. A
// failed fetch calls neither, and a failed beforeCommands runs no command and
// reports the install to Nodeward as over.
func TestRunFetchedOrder(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name             string
		fetchErr, before error
		want             []string
		wantErr          error
	}{
		{name: "success", want: []string{"fetch", "before", "run"}},
		{name: "the fetch fails", fetchErr: boom, want: []string{"fetch"}, wantErr: boom},
		{name: "before fails", before: boom, want: []string{"fetch", "before", "report"}, wantErr: boom},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var calls []string
			old := reportInstallError
			reportInstallError = func() { calls = append(calls, "report") }
			defer func() { reportInstallError = old }()

			err := runFetched(
				func() (*pb.InstallCommandList, error) {
					calls = append(calls, "fetch")
					return &pb.InstallCommandList{}, c.fetchErr
				},
				func() error { calls = append(calls, "before"); return c.before },
				func(*pb.InstallCommandList) error { calls = append(calls, "run"); return nil },
			)
			if !errors.Is(err, c.wantErr) {
				t.Errorf("err = %v, want %v", err, c.wantErr)
			}
			if !slices.Equal(calls, c.want) {
				t.Errorf("calls = %v, want %v", calls, c.want)
			}
		})
	}
}
