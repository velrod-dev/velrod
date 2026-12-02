package machines

import (
	"errors"
	"testing"

	"github.com/darseen/velrod/apps/server/internal/database/databasetest"
)

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreCreateAndList(t *testing.T) {
	store := NewStore(databasetest.NewMigrated(t))
	ctx := t.Context()

	first, err := store.Create(ctx, New{Name: "cp-1", Address: "Node1.Example.com", SSHPort: 22, SSHUser: "root"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Address != "node1.example.com" || first.ID.Version() != 7 || first.CreatedAt.IsZero() {
		t.Fatalf("stored %+v, want a normalized address, a UUIDv7 and a creation time", first)
	}
	if _, err := store.Create(ctx, New{Name: "worker-1", Address: "10.0.0.2", SSHPort: 2222, SSHUser: "admin"}); err != nil {
		t.Fatal(err)
	}

	list, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != first.ID || list[1].Name != "worker-1" || list[1].SSHPort != 2222 {
		t.Fatalf("list = %+v, want cp-1 then worker-1", list)
	}
}

func TestStoreRejectsDuplicates(t *testing.T) {
	store := NewStore(databasetest.NewMigrated(t))
	ctx := t.Context()
	if _, err := store.Create(ctx, New{Name: "cp-1", Address: "node1.example.com", SSHPort: 22, SSHUser: "root"}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		n    New
		want error
	}{
		{"same name", New{Name: "cp-1", Address: "10.0.0.9", SSHPort: 22, SSHUser: "root"}, ErrNameTaken},
		// A different spelling of the same host must still count as the same machine
		{"same address and port", New{Name: "cp-2", Address: "NODE1.example.com.", SSHPort: 22, SSHUser: "root"}, ErrAddressTaken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := store.Create(ctx, tt.n); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}

	// The same host on another port is a different SSH endpoint
	if _, err := store.Create(ctx, New{Name: "cp-2", Address: "node1.example.com", SSHPort: 2222, SSHUser: "root"}); err != nil {
		t.Fatalf("same host on another port: %v", err)
	}
}

func TestStoreValidatesBeforeTouchingTheDatabase(t *testing.T) {
	// A nil pool would panic if Create reached the database
	_, err := NewStore(nil).Create(t.Context(), New{Name: "cp-1", Address: "bad address", SSHPort: 22, SSHUser: "root"})
	if _, ok := errors.AsType[*ValidationError](err); !ok {
		t.Fatalf("err = %v, want a *ValidationError", err)
	}
}
