// Scan-3 live-route fix (#135): the public-name rescue in the internalOnly
// sweep must follow the emitted-row rule — a disabled public row emits no
// visible row, so it may not clear a shared internal name out of the sweep.
package api_test

import (
	"encoding/json"
	"testing"

	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

func TestLiveInternalNameNotRescuedByDisabledPublicRow(t *testing.T) {
	flights := map[int64]map[string]int{}
	streams := map[int64][]proxy.Stream{}
	e := newLiveEnv(t, fakeFlight{byUser: flights, streams: streams})
	friID := userID(t, e.db, "friend")
	var bID int64
	if err := e.db.QueryRow(`SELECT id FROM backends WHERE name='eng'`).Scan(&bID); err != nil {
		t.Fatal(err)
	}
	// An enabled INTERNAL row and a DISABLED PUBLIC row share the name "x"
	// (same-name rows live on different backends — one backend cannot
	// carry the same name twice).
	if _, err := store.CreateModel(e.db, bID, "up-i", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE models SET visibility='internal' WHERE name='x'`); err != nil {
		t.Fatal(err)
	}
	b2, err := store.CreateBackend(e.db, "eng2", "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := store.CreateModel(e.db, b2.ID, "up-p", "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE models SET enabled=0 WHERE id=?`, pub.ID); err != nil {
		t.Fatal(err)
	}
	// Live traffic on the internal row's name.
	flights[friID] = map[string]int{"x": 1}
	streams[friID] = append(streams[friID], proxy.Stream{UserID: friID, Model: "x"})

	friTok := liveLogin(t, e, "friend", "userpass1")
	resp := liveGet(t, e, "/api/live", friTok)
	var r liveResp
	json.NewDecoder(resp.Body).Decode(&r)
	resp.Body.Close()
	for _, a := range r.Active {
		if a.Model == "x" {
			t.Fatalf("internal-only name surfaced in active: %+v", r.Active)
		}
	}
	for _, u := range r.Util {
		if u.Model == "x" {
			t.Fatalf("internal-only name surfaced in util: %+v", r.Util)
		}
	}
}
