package branch

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dbtwinhq/dbtwin/internal/config"
	"github.com/dbtwinhq/dbtwin/internal/zfs"
)

// testConfig is the default layout: main is tank/mysql-main,
// branches are tank/mysql-<name>.
func testConfig(limit int) config.Config {
	return config.Config{
		Pool:         "tank",
		MainDataset:  "tank/mysql-main",
		BranchPrefix: "tank/mysql-",
		MaxBranches:  limit,
	}
}

// pool returns what "zfs list" would give: the pool, main,
// one dataset that is not a branch, and n branches.
func pool(n int) []zfs.Dataset {
	ds := []zfs.Dataset{
		{Name: "tank"},
		{Name: "tank/mysql-main"},
		{Name: "tank/other"},
	}
	for i := 1; i <= n; i++ {
		ds = append(ds, zfs.Dataset{Name: fmt.Sprintf("tank/mysql-pr-%d", i)})
	}
	return ds
}

func TestCountBranchesSkipsMainAndOthers(t *testing.T) {
	if got := countBranches(testConfig(20), pool(3)); got != 3 {
		t.Fatalf("countBranches = %d, want 3 (main and tank/other must not count)", got)
	}
}

func TestOverLimit(t *testing.T) {
	tests := []struct {
		name     string
		max      int
		branches int
		wantErr  bool
	}{
		{"under the limit", 20, 3, false},
		{"one below the limit", 20, 19, false},
		{"at the limit", 20, 20, true},
		{"above the limit (max lowered later)", 2, 5, true},
		{"0 means no limit", 0, 100, false},
		{"limit 1, no branches yet", 1, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := overLimit(testConfig(tc.max), pool(tc.branches))
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("got error %v, want none", err)
				}
				return
			}
			if !errors.Is(err, ErrBranchLimit) {
				t.Fatalf("got %v, want ErrBranchLimit", err)
			}
		})
	}
}

func TestOverLimitMessage(t *testing.T) {
	err := overLimit(testConfig(20), pool(20))
	want := "branch limit reached (20 of 20). Delete a branch with `dbtwin delete <name>` or raise max_branches in the config."
	if err == nil || err.Error() != want {
		t.Fatalf("message = %v\nwant      %s", err, want)
	}
}

func TestIsBranch(t *testing.T) {
	cfg := testConfig(20)
	tests := map[string]bool{
		"tank/mysql-pr-1": true,
		"tank/mysql-main": false, // main starts with the prefix too
		"tank/other":      false,
		"tank":            false,
	}
	for dataset, want := range tests {
		if got := isBranch(cfg, dataset); got != want {
			t.Errorf("isBranch(%q) = %v, want %v", dataset, got, want)
		}
	}
}

// The limit check must come after the name check, so a bad name
// gets ErrInvalidName even when the server is full. create stops at
// checkName before it calls zfs or docker, so this runs anywhere.
func TestCreateBadNameBeforeLimit(t *testing.T) {
	_, err := Create(testConfig(1), "bad name!")
	if !errors.Is(err, ErrInvalidName) {
		t.Fatalf("got %v, want ErrInvalidName", err)
	}
	if strings.Contains(fmt.Sprint(err), "limit") {
		t.Fatalf("bad name must not report the limit: %v", err)
	}
}
