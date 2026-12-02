// #118 ocr: the per-image price rides its own store door
// (updateModelPriceImageTx), separate from updateModelTx's [4] token-price
// array whose non-negativity is validated upstream at the API. This backstop
// must reject negatives HERE too — a negative per-image price would bill
// negative cost (free images plus a growing credit) into the ledger sum.
package store_test

import (
	"errors"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestPriceImageStoreGuard(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/priceimage.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up", "img-model")
	if err != nil {
		t.Fatal(err)
	}

	neg := int64(-1)
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{PriceImage: &neg}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("negative price_image = %v, want ErrInvalid", err)
	}
	got, err := store.ModelByID(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PriceImage != 0 {
		t.Errorf("refused PATCH mutated the row: price_image = %d", got.PriceImage)
	}

	for _, want := range []int64{0, 40000} {
		p := want
		if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{PriceImage: &p}); err != nil {
			t.Fatalf("price_image=%d: %v", want, err)
		}
		got, err := store.ModelByID(d, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.PriceImage != want {
			t.Errorf("price_image = %d, want %d", got.PriceImage, want)
		}
	}
}
