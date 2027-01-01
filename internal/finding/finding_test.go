package finding

import "testing"

func TestIDIgnoresValuesButNotPlace(t *testing.T) {
	a := Finding{Type: FieldMissing, Scenario: "orders", Step: 2, Path: "$.customer", Before: `"Ana"`}
	b := a
	b.Before, b.Message, b.Places = `"Ben"`, "other words", 4
	if a.ID() != b.ID() {
		t.Errorf("same place, different IDs: %s and %s", a.ID(), b.ID())
	}
	for _, change := range []func(*Finding){
		func(f *Finding) { f.Type = FieldNull },
		func(f *Finding) { f.Scenario = "other" },
		func(f *Finding) { f.Step = 3 },
		func(f *Finding) { f.Path = "$.total" },
	} {
		c := a
		change(&c)
		if c.ID() == a.ID() {
			t.Errorf("%+v shares an ID with %+v", c, a)
		}
	}
}

func TestGroup(t *testing.T) {
	item := Finding{Type: FieldMissing, Level: High, Step: 2, Path: "$[*].customer"}
	got := Group([]Finding{{Type: FieldAdded, Level: Low, Step: 1, Path: "$.x"}, item, item, item})
	if len(got) != 2 || got[0].Places != 3 || got[0].Level != High || got[1].Places != 1 {
		t.Errorf("got %+v", got)
	}
	if AtLeast(got, Medium) != 1 || AtLeast(got, Low) != 2 {
		t.Error("wrong counts by level")
	}
}
