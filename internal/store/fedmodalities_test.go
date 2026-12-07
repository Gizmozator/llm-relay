// Modalities on the federation wire (#147): the provider's declared
// capability pair is selected out of its own row, travels on the catalog
// frame, and persists on the borrowed row — so the receiving relay's input
// gate judges a borrowed model by what the provider's engine accepts instead
// of the 'text' column default. Absent (a pre-#147 peer) lands text: exactly
// the row a pre-#147 materialization produced.
package store_test

import (
	"database/sql"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// declareMods sets a row's declared pair through the same door the drawer's
// re-detect uses (source auto).
func declareMods(t *testing.T, d *sql.DB, id int64, in, out []string) {
	t.Helper()
	if _, err := store.SetModelDetection(d, id, in, out, nil); err != nil {
		t.Fatal(err)
	}
}

// setModsCSV writes the stored columns verbatim — the shape a row can be in
// when nothing ever declared anything on it (the empty CSV a pre-#119 row can
// carry), which the validated doors refuse to write.
func setModsCSV(t *testing.T, d *sql.DB, id int64, in, out string) {
	t.Helper()
	if _, err := d.Exec(`UPDATE models SET input_modalities=?, output_modalities=? WHERE id=?`,
		in, out, id); err != nil {
		t.Fatal(err)
	}
}

// storedMods reads one row's stored pair as CSV (the form the gate reads).
func storedMods(t *testing.T, d *sql.DB, name string) (string, string) {
	t.Helper()
	var in, out string
	if err := d.QueryRow(`SELECT input_modalities, output_modalities FROM models WHERE name=?`,
		name).Scan(&in, &out); err != nil {
		t.Fatalf("read modalities for %q: %v", name, err)
	}
	return in, out
}

// localShareable makes a local shared model row with a declared pair.
func localShareable(t *testing.T, d *sql.DB, name string, in, out []string) *store.Model {
	t.Helper()
	b, err := store.CreateBackend(d, "engine-"+name, "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, name+"-up", name)
	if err != nil {
		t.Fatal(err)
	}
	declareMods(t, d, m.ID, in, out)
	fedAll(t, d, m.ID)
	return m
}

// A spoke row declaring image input must materialize on the hub WITH image
// input (the regression this ticket exists for), and a later re-push that
// changes the declaration refreshes it: the provider owns the pair, so its
// correction is the only repair path a borrowed row has.
func TestUpsertFedModelModalities(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/vision", UpstreamModel: "vision",
		InputModalities: []string{"image", "text"}, OutputModalities: []string{"text"}}
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	gotIn, gotOut := storedMods(t, d, "hub/vision")
	if gotIn != "image,text" || gotOut != "text" {
		t.Fatalf("insert stored %q/%q, want image,text / text", gotIn, gotOut)
	}

	// Accept the birth gate so the next re-push lands on the plain (ungated)
	// UPDATE arm — the arm every routine provider re-push takes.
	var id int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/vision'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, id); err != nil {
		t.Fatal(err)
	}
	// Re-push at the stored prices: the provider corrects its declaration and
	// the row follows. The replacement is a second NON-DEFAULT pair, so an arm
	// that quietly wrote the column default would not pass this by accident.
	in.InputModalities = []string{"audio", "text"}
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if gotIn, _ = storedMods(t, d, "hub/vision"); gotIn != "audio,text" {
		t.Fatalf("re-push stored %q, want audio,text (a re-pushed declaration refreshes the row)", gotIn)
	}

	// A frame from an OLD peer carries nothing: absent lands the text
	// default, i.e. the row a pre-#147 materialization produced.
	in.InputModalities = nil
	in.OutputModalities = nil
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if gotIn, gotOut = storedMods(t, d, "hub/vision"); gotIn != "text" || gotOut != "text" {
		t.Fatalf("old-sender frame stored %q/%q, want text / text", gotIn, gotOut)
	}
}

// The third UPDATE arm: a routine equal-price re-push of a BIRTH-GATED row
// (what a spoke's post-reconnect catalog push is). The gate and its proposal
// stay exactly as they are (#124) — but every non-price field still applies,
// so a corrected declaration lands while the price still awaits acceptance.
func TestUpsertFedModelModalitiesBirthGateRepush(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/born-repush", UpstreamModel: "born",
		PriceIn: 3, PriceOut: 4, InputModalities: []string{"image", "text"}}
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	in.InputModalities = []string{"audio", "text"}
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := d.QueryRow(`SELECT price_pending FROM models WHERE name='hub/born-repush'`).
		Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatal("a birth gate must survive an equal-price re-push (#124)")
	}
	if gotIn, _ := storedMods(t, d, "hub/born-repush"); gotIn != "audio,text" {
		t.Fatalf("birth-gated re-push stored %q, want audio,text (non-price fields still apply)", gotIn)
	}
}

// The #59 CHANGE-gate arm applies every non-price field (the documented rule,
// same as the #113 stamp): a repricing frame that also corrects the modality
// pair must not silently drop the correction while the price awaits acceptance.
func TestUpsertFedModelModalitiesPriceGateArm(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/gated", UpstreamModel: "gated",
		PriceIn: 100, PriceOut: 200, InputModalities: []string{"text"}}
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	in.PriceIn = 50 // reprice → the gate arms
	in.InputModalities = []string{"image", "text"}
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := d.QueryRow(`SELECT price_pending FROM models WHERE name='hub/gated'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatal("price gate did not arm")
	}
	if gotIn, _ := storedMods(t, d, "hub/gated"); gotIn != "image,text" {
		t.Fatalf("gated update stored %q, want image,text (non-price fields must still apply)", gotIn)
	}
}

// The birth-gate INSERT arm (#124) and its #128 auto-accept twin must land the
// pair too — they share the column list precisely so a column cannot arrive in
// one arm only.
func TestUpsertFedModelModalitiesBirthGateArms(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/born", UpstreamModel: "born",
		PriceIn: 7, PriceOut: 9,
		InputModalities: []string{"image", "text"}, OutputModalities: []string{"audio", "text"}}
	gate, err := store.UpsertFedModelGated(d, syn.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if gate != store.PriceGateBirth {
		t.Fatalf("gate = %v, want birth", gate)
	}
	if gotIn, gotOut := storedMods(t, d, "hub/born"); gotIn != "image,text" || gotOut != "audio,text" {
		t.Fatalf("birth-gated insert stored %q/%q, want image,text / audio,text", gotIn, gotOut)
	}
	// Accepted price + restart (purge → fresh INSERT at the same price): the
	// #128 auto-accept arm lands the pair as well.
	var id int64
	if err := d.QueryRow(`SELECT id FROM models WHERE name='hub/born'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptFedModelPrice(d, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM models WHERE name='hub/born'`); err != nil {
		t.Fatal(err)
	}
	in.InputModalities = []string{"image"}
	if _, err := store.UpsertFedModelGated(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	if gotIn, _ := storedMods(t, d, "hub/born"); gotIn != "image" {
		t.Fatalf("auto-accepted re-materialization stored %q, want image", gotIn)
	}
}

// A frame is a peer's claim, so nothing the local PATCH doors would refuse may
// land in the columns: unknown tokens are dropped, and a direction left empty
// falls back to the text default (the same floor every other modality door
// applies).
func TestUpsertFedModelModalitiesSanitized(t *testing.T) {
	d := migratedDB(t)
	syn, err := store.EnsureSyntheticBackend(d, "hub", "hub://c1")
	if err != nil {
		t.Fatal(err)
	}
	in := store.FedModelInput{Name: "hub/odd", UpstreamModel: "odd",
		InputModalities:  []string{"image", "banana", "image", ""},
		OutputModalities: []string{"banana"}}
	if err := store.UpsertFedModel(d, syn.ID, in); err != nil {
		t.Fatal(err)
	}
	gotIn, gotOut := storedMods(t, d, "hub/odd")
	if gotIn != "image" {
		t.Fatalf("unknown token survived: %q", gotIn)
	}
	if gotOut != "text" {
		t.Fatalf("garbage-only direction stored %q, want the text default", gotOut)
	}
}

// The outbound share query carries the provider's own pair (spoke→hub, hub→
// spoke and the peering share lists all read this one column list).
func TestListSpokeShareableCarriesModalities(t *testing.T) {
	d := migratedDB(t)
	localShareable(t, d, "vision", []string{"image", "text"}, []string{"text"})
	got, err := store.ListSpokeShareable(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("shareable = %d rows, want 1", len(got))
	}
	if strings.Join(got[0].InputModalities, ",") != "image,text" {
		t.Fatalf("shareable input = %v, want [image text]", got[0].InputModalities)
	}
	if strings.Join(got[0].OutputModalities, ",") != "text" {
		t.Fatalf("shareable output = %v, want [text]", got[0].OutputModalities)
	}
	// A row that declares nothing publishes the text statement, never an
	// empty list (an empty wire list would mean "old sender" downstream).
	quiet := localShareable(t, d, "plain", []string{"text"}, []string{"text"})
	setModsCSV(t, d, quiet.ID, "", "")
	got, err = store.ListSpokeShareable(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range got {
		if m.Name != "plain" {
			continue
		}
		if strings.Join(m.InputModalities, ",") != "text" || strings.Join(m.OutputModalities, ",") != "text" {
			t.Fatalf("undeclared row published %v/%v, want [text]/[text]",
				m.InputModalities, m.OutputModalities)
		}
	}
}

// The spoke group fold publishes the UNION its own catalog shows for the
// pooled name: a pool with one image-capable member publishes image input
// (the permissive fold the local gate already uses — not the conservative
// min/AND the numeric fields fold with).
func TestSpokePublishGroupModalityUnion(t *testing.T) {
	d := migratedDB(t)
	text := localShareable(t, d, "pool-text", []string{"text"}, []string{"text"})
	vision := localShareable(t, d, "pool-vision", []string{"image", "text"}, []string{"image"})
	newGroup(t, d, "pool", text.ID, vision.ID)

	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	var entry *store.CatalogShareableModel
	for i := range rep.Models {
		if rep.Models[i].Name == "pool" {
			entry = &rep.Models[i]
		}
	}
	if entry == nil {
		t.Fatalf("group did not publish: %v", rep.Problems)
	}
	if got := strings.Join(entry.InputModalities, ","); got != "image,text" {
		t.Fatalf("group input union = %q, want image,text", got)
	}
	if got := strings.Join(entry.OutputModalities, ","); got != "image,text" {
		t.Fatalf("group output union = %q, want image,text", got)
	}

	// A text-only pool stays a text statement (the union of nothing stated
	// is the honest default, never an empty set).
	plainA := localShareable(t, d, "flat-a", []string{"text"}, []string{"text"})
	plainB := localShareable(t, d, "flat-b", []string{"text"}, []string{"text"})
	setModsCSV(t, d, plainA.ID, "", "")
	setModsCSV(t, d, plainB.ID, "", "")
	newGroup(t, d, "flat", plainA.ID, plainB.ID)
	rep, err = store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rep.Models {
		if m.Name == "flat" && (strings.Join(m.InputModalities, ",") != "text" ||
			strings.Join(m.OutputModalities, ",") != "text") {
			t.Fatalf("text-only pool published %v/%v, want [text]/[text]",
				m.InputModalities, m.OutputModalities)
		}
	}
}

// A group member that is NOT shareable does not widen the published union:
// the fold runs over the shareable members, which is the only set a hub
// request can reach.
func TestSpokePublishGroupUnionIgnoresUnsharedMember(t *testing.T) {
	d := migratedDB(t)
	shared := localShareable(t, d, "u-text", []string{"text"}, []string{"text"})
	vision := localShareable(t, d, "u-vision", []string{"image"}, []string{"text"})
	if err := store.SetModelFedVisibility(d, vision.ID, store.FedVisOff, nil); err != nil {
		t.Fatal(err)
	}
	newGroup(t, d, "u-pool", shared.ID, vision.ID)
	rep, err := store.SpokePublishReport(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rep.Models {
		if m.Name != "u-pool" {
			continue
		}
		if got := strings.Join(m.InputModalities, ","); got != "text" {
			t.Fatalf("union over shareable members = %q, want text (the withheld member is not on offer)", got)
		}
		return
	}
	t.Fatalf("group did not publish: %v", rep.Problems)
}

// hub↔hub peering: the link's share list reuses the same column list, so a
// partner learns the declared pair the same way a hub learns a spoke's.
func TestPeerLinkShareModelsCarryModalities(t *testing.T) {
	d := migratedDB(t)
	if err := store.PutFederationSettings(d, store.FederationSettings{
		Role: store.FedRoleHub, FedName: "relay-a"}); err != nil {
		t.Fatal(err)
	}
	link, _, err := store.CreatePeerLink(d, "to-partner", "https://relay.example.fi", "",
		store.PeerDirListener)
	if err != nil {
		t.Fatal(err)
	}
	m := localShareable(t, d, "peer-vision", []string{"image", "text"}, []string{"text"})
	if err := store.SetPeerLinkShare(d, link.ID, []int64{m.ID}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := store.PeerLinkShareModels(d, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("share list = %d rows, want 1", len(got))
	}
	if strings.Join(got[0].InputModalities, ",") != "image,text" {
		t.Fatalf("link share input = %v, want [image text]", got[0].InputModalities)
	}
}
