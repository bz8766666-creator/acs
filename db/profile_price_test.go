package db

import "testing"

func TestProfilePriceRoundTrip(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	id, err := d.SaveProfile(&LLMProfile{
		Name: "t-prices", Format: "openai", Model: "m", APIKey: "k",
		InputCostPerMTok: 1.5, OutputCostPerMTok: 6, CachedInputCostPerMTok: 0.3,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
	p, err := d.ProfileByID(id)
	if err != nil || p == nil {
		t.Fatalf("ProfileByID: %v %v", err, p)
	}
	if p.InputCostPerMTok != 1.5 || p.OutputCostPerMTok != 6 || p.CachedInputCostPerMTok != 0.3 {
		t.Fatalf("prices=%v/%v/%v", p.InputCostPerMTok, p.OutputCostPerMTok, p.CachedInputCostPerMTok)
	}
	p.InputCostPerMTok = 2
	p.OutputCostPerMTok = 8
	p.CachedInputCostPerMTok = 0.5
	p.APIKey = ""
	if _, err := d.SaveProfile(p); err != nil {
		t.Fatal(err)
	}
	ps, err := d.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, x := range ps {
		if x.ID == id {
			found = x.InputCostPerMTok == 2 && x.OutputCostPerMTok == 8 && x.CachedInputCostPerMTok == 0.5
		}
	}
	if !found {
		t.Fatalf("updated prices not found in list")
	}
}
