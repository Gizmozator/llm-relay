// capableMembers (#172) unit pins: the narrowing itself, independent of the
// HTTP path, including the multi-modality case where every carried modality is
// declared by SOME member but no single member declares them all.
package proxy

import (
	"testing"

	"llm-relay/internal/store"
)

func memberWith(id int64, in ...string) store.GroupMember {
	return store.GroupMember{
		ModelID: id,
		Model:   &store.Model{ID: id, Name: "m", InputModalities: in},
		Backend: &store.Backend{ID: id, Enabled: true},
	}
}

func ids(members []store.GroupMember) []int64 {
	out := make([]int64, 0, len(members))
	for _, m := range members {
		out = append(out, m.ModelID)
	}
	return out
}

func TestCapableMembers(t *testing.T) {
	text := memberWith(1, "text")
	vision := memberWith(2, "text", "image")
	audio := memberWith(3, "text", "audio")
	none := store.GroupMember{ModelID: 4, Model: nil, Backend: &store.Backend{ID: 4}}
	all := []store.GroupMember{text, vision, audio, none}

	cases := []struct {
		name    string
		carried map[string]bool
		want    []int64
		gap     string
	}{
		{"nothing carried: every member stays", map[string]bool{}, []int64{1, 2, 3, 4}, ""},
		{"image: only the member that declares it", map[string]bool{"image": true}, []int64{2}, ""},
		{"audio: only the member that declares it", map[string]bool{"audio": true}, []int64{3}, ""},
		{"both, no single member covers them", map[string]bool{"image": true, "audio": true}, nil, ""},
		{"video: nobody declares it", map[string]bool{"video": true}, nil, "video"},
		{"image+video: the undeclared one is what to name", map[string]bool{"image": true, "video": true}, nil, "video"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, gap := capableMembers(all, c.carried)
			if len(got) != len(c.want) {
				t.Fatalf("members = %v, want %v", ids(got), c.want)
			}
			for i := range got {
				if got[i].ModelID != c.want[i] {
					t.Fatalf("members = %v, want %v", ids(got), c.want)
				}
			}
			if gap != c.gap {
				t.Errorf("gap = %q, want %q", gap, c.gap)
			}
		})
	}
	// A member that declares nothing reads as text-only (the column default),
	// so any carried non-text modality excludes it — but it stays for a plain
	// text request, which is never gated.
	bare := store.GroupMember{ModelID: 5, Model: &store.Model{ID: 5, Name: "bare"},
		Backend: &store.Backend{ID: 5, Enabled: true}}
	if got, _ := capableMembers([]store.GroupMember{bare}, map[string]bool{"image": true}); len(got) != 0 {
		t.Errorf("undeclared member accepted image input: %v", ids(got))
	}
	if got, _ := capableMembers([]store.GroupMember{bare}, nil); len(got) != 1 {
		t.Errorf("undeclared member dropped for a text request: %v", ids(got))
	}
}
