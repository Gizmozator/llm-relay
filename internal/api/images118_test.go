// price_image door matrix (#118): the per-image price rides the same door
// as the token prices — editable wherever prices are editable (admin PATCH,
// owner PATCH on an own-backend row), refused on a synthetic (peer://) row
// by the existing federated freeze.
package api_test

import (
	"net/http"
	"testing"

	"llm-relay/internal/store"
)

func TestPriceImageDoorMatrix(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	admin := login(t, e)

	// Admin-owned local row: price_image edits and round-trips.
	be, err := store.CreateBackend(e.db, "local", "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(e.db, be.ID, "up-img", "img-model")
	if err != nil {
		t.Fatal(err)
	}
	resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"price_image":40000}`, admin)
	if resp.StatusCode != 200 {
		t.Fatalf("admin price_image PATCH = %d, want 200", resp.StatusCode)
	}
	var pm store.Model
	ubDecode(t, resp, &pm)
	if pm.PriceImage != 40000 {
		t.Errorf("price_image = %d, want 40000", pm.PriceImage)
	}
	// Rides the token-price validation: negative is refused.
	if resp := e.do(t, "PATCH", pathf("/api/admin/models/%d", m.ID), `{"price_image":-1}`, admin); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("negative price_image = %d, want 400", resp.StatusCode)
	}

	// Synthetic (peer://) row: the federated freeze refuses the field —
	// price_image is peer-owned like every other price.
	fed := newFederatedModel(t, e, "peer7", store.PeerBackendURL(7), "shared-img")
	resp = e.do(t, "PATCH", pathf("/api/admin/models/%d", fed.ID), `{"price_image":1}`, admin)
	if resp.StatusCode != 400 {
		resp.Body.Close()
		t.Fatalf("price_image on a synthetic row = %d, want 400", resp.StatusCode)
	}
	if msg := errMessage(t, resp); msg == "" {
		t.Error("synthetic refusal carried no message")
	}
	got, err := store.ModelByID(e.db, fed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PriceImage != 0 {
		t.Errorf("refused PATCH leaked: price_image = %d", got.PriceImage)
	}

	// Owner surface (#36): price_image rides the owner's price set on an
	// own-backend row.
	ubOn(t, e)
	alice, _ := ubUser(t, e, "alice")
	own := umModel(t, e, alice, "gpu-img")
	resp = e.do(t, "PATCH", pathf("/api/models/%d", own.ID), `{"price_image":1234}`, alice)
	if resp.StatusCode != 200 {
		t.Fatalf("owner price_image PATCH = %d, want 200", resp.StatusCode)
	}
	var om store.Model
	ubDecode(t, resp, &om)
	if om.PriceImage != 1234 {
		t.Errorf("owner price_image = %d, want 1234", om.PriceImage)
	}
	if resp := e.do(t, "PATCH", pathf("/api/models/%d", own.ID), `{"price_image":-5}`, alice); resp.StatusCode != 400 {
		resp.Body.Close()
		t.Errorf("owner negative price_image = %d, want 400", resp.StatusCode)
	}
}
