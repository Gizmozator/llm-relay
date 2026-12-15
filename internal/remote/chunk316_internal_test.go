// Chunk-policy pin for the remote-backend res_body producer (#316 review
// F7): the O6 slow-link envelope binds EVERY producer, not just the fed
// lane's servedWriter. The relay's non-streaming path buffers the whole
// upstream body and writes it in ONE call into edgeWriter, so a
// MaxBody-granular chunk here turns any non-streaming reply above 3 MiB
// into a single ~42.7 MiB frame — the exact mid-flush channel death O6
// exists to prevent, on the relay→connector link. The policy constant is
// shared (fed.ResBodyChunk) so the lanes cannot drift; the literal here
// pins the value itself, mirroring the fed lane's slowlink316 test.
package remote

import (
	"testing"

	"llm-relay/internal/fed"
)

func TestEdgeWriterChunksBelowPolicyCap(t *testing.T) {
	const maxChunk = 3 << 20
	var sizes []int
	w := &edgeWriter{id: "r1", send: func(f fed.Frame) error {
		if rb, ok := f.(*fed.ResBody); ok {
			sizes = append(sizes, len(rb.Data))
		}
		return nil
	}}
	payload := make([]byte, 7<<20)
	n, err := w.Write(payload)
	if err != nil {
		t.Fatal(err)
	}
	if n != len(payload) {
		t.Fatalf("Write = %d, want %d", n, len(payload))
	}
	if len(sizes) == 0 {
		t.Fatal("no res_body frames emitted")
	}
	total := 0
	for _, s := range sizes {
		if s > maxChunk {
			t.Fatalf("res_body chunk = %d bytes > 3 MiB: a single frame that size dies mid-flush on a slow link (#316 F7)", s)
		}
		total += s
	}
	if total != len(payload) {
		t.Fatalf("chunked total = %d, want %d", total, len(payload))
	}
}
