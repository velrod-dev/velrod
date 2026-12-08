package nodes

import "testing"

func TestIdentitySame(t *testing.T) {
	w2 := Identity{"0f1e2d3c4b5a69788796a5b4c3d2e1f0", "a1b2c3d4-0000-4000-8000-000000000001"}
	for _, tt := range []struct {
		name  string
		other Identity
		want  bool
	}{
		{"the same server", w2, true},
		{"as another tool writes it", Identity{" 0F1E2D3C4B5A69788796A5B4C3D2E1F0\n", "A1B2C3D4-0000-4000-8000-000000000001"}, true},
		{"another machine ID", Identity{"ffffffffffffffffffffffffffffffff", w2.SystemUUID}, false},
		{"a clone, with the machine ID but not the system UUID", Identity{w2.MachineID, "a1b2c3d4-0000-4000-8000-000000000002"}, false},
		{"a server without firmware tables", Identity{w2.MachineID, ""}, true},
		{"no machine ID", Identity{"", w2.SystemUUID}, false},
	} {
		if got := w2.Same(tt.other); got != tt.want {
			t.Errorf("%s: Same = %v, want %v", tt.name, got, tt.want)
		}
		if got := tt.other.Same(w2); got != tt.want {
			t.Errorf("%s, the other way round: Same = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestParseIdentity(t *testing.T) {
	for _, tt := range []struct {
		name, out string
		want      Identity
		ok        bool
	}{
		{"both", "65d793efbf794534bf0976ebd8397976\n65d793ef-bf79-4534-bf09-76ebd8397976\n", Identity{"65d793efbf794534bf0976ebd8397976", "65d793ef-bf79-4534-bf09-76ebd8397976"}, true},
		{"no firmware tables", "65d793efbf794534bf0976ebd8397976\n", Identity{MachineID: "65d793efbf794534bf0976ebd8397976"}, true},
		{"nothing", "\n", Identity{}, false},
	} {
		if got, ok := ParseIdentity(tt.out); got != tt.want || ok != tt.ok {
			t.Errorf("%s: ParseIdentity = %+v, %v; want %+v, %v", tt.name, got, ok, tt.want, tt.ok)
		}
	}
}
