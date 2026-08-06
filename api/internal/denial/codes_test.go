package denial

import "testing"

func TestLookupKnownCodes(t *testing.T) {
	tests := []struct {
		name        string
		code        string
		wantCode    string
		wantCat     Category
		wantOwner   Owner
		wantRecover bool
	}{
		{"deductible", "1", "1", CategoryPatientResponsibility, OwnerMember, true},
		{"missing information is the EVV case", "16", "16", CategoryEVVData, OwnerAgency, true},
		{"duplicate is not recoverable", "18", "18", CategoryDuplicate, OwnerAgency, false},
		{"timely filing is not recoverable", "29", "29", CategoryTimelyFiling, OwnerAgency, false},
		{"fee schedule is a write-off nobody owns", "45", "45", CategoryContractual, OwnerNone, false},
		{"medical necessity is the payer's to reverse", "50", "50", CategoryMedicalNecessity, OwnerPayer, true},
		{"missing authorization", "197", "197", CategoryAuthorization, OwnerAgency, true},
		{"alphanumeric codes work", "B7", "B7", CategoryProviderEnrollment, OwnerAgency, true},
		{"lowercase is normalized", "b7", "B7", CategoryProviderEnrollment, OwnerAgency, true},
		{"whitespace is trimmed", "  197  ", "197", CategoryAuthorization, OwnerAgency, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Lookup(tt.code)
			if got.Code != tt.wantCode {
				t.Errorf("Code = %q, want %q", got.Code, tt.wantCode)
			}
			if got.Category != tt.wantCat {
				t.Errorf("Category = %q, want %q", got.Category, tt.wantCat)
			}
			if got.Owner != tt.wantOwner {
				t.Errorf("Owner = %q, want %q", got.Owner, tt.wantOwner)
			}
			if got.Recoverable != tt.wantRecover {
				t.Errorf("Recoverable = %v, want %v", got.Recoverable, tt.wantRecover)
			}
			if got.SuggestedAction == "" {
				t.Error("SuggestedAction is empty; a worklist row with no next action is useless")
			}
		})
	}
}

// An unknown code must degrade to a usable row, never to an error. A payer
// introducing a code we have not catalogued should not break ingest.
func TestLookupUnknownCodeDegradesGracefully(t *testing.T) {
	got := Lookup("ZZ99")
	if got.Code != "ZZ99" {
		t.Errorf("Code = %q, want ZZ99 (the normalized input, so the row is still identifiable)", got.Code)
	}
	if got.Category != CategoryOther {
		t.Errorf("Category = %q, want OTHER", got.Category)
	}
	if got.SuggestedAction == "" {
		t.Error("unknown codes still need an action telling the reader what to do")
	}
	if Known("ZZ99") {
		t.Error("Known reported true for an uncatalogued code")
	}
}

func TestLookupEmptyCode(t *testing.T) {
	got := Lookup("")
	if got.Category != CategoryOther {
		t.Errorf("Category = %q, want OTHER for an empty code", got.Category)
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"b7":     "B7",
		" 197 ":  "197",
		"":       "",
		"\t45\n": "45",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

// All must be sorted deterministically: numeric codes ascending, then
// alphanumeric. The API serves this list straight to the UI, and an unstable
// order makes the reference table appear to shuffle between requests.
func TestAllIsSortedNumericThenAlpha(t *testing.T) {
	all := All()
	if len(all) == 0 {
		t.Fatal("catalogue is empty")
	}
	seenAlpha := false
	prevNum := -1
	for _, c := range all {
		if isNumeric(c.Code) {
			if seenAlpha {
				t.Errorf("numeric code %q appears after an alphanumeric code", c.Code)
			}
			if n := numeric(c.Code); n < prevNum {
				t.Errorf("numeric codes out of order: %d after %d", n, prevNum)
			} else {
				prevNum = n
			}
			continue
		}
		seenAlpha = true
	}
}

// Every catalogue entry must carry a category that Categories() knows about,
// otherwise the API's category filter can never match it and those denials
// become invisible in the UI.
func TestEveryCatalogueCategoryIsExposed(t *testing.T) {
	exposed := map[Category]bool{}
	for _, c := range Categories() {
		exposed[c] = true
	}
	for _, code := range All() {
		if !exposed[code.Category] {
			t.Errorf("code %s has category %q which Categories() does not list", code.Code, code.Category)
		}
	}
}

func TestEveryCategoryHasALabel(t *testing.T) {
	for _, c := range Categories() {
		if c.Label() == "" {
			t.Errorf("category %q has no label", c)
		}
		if c.Label() == "Other" && c != CategoryOther {
			t.Errorf("category %q fell through to the Other label", c)
		}
	}
}

func TestCatalogueSelfConsistency(t *testing.T) {
	for key, c := range catalogue {
		if key != c.Code {
			t.Errorf("catalogue key %q does not match entry code %q", key, c.Code)
		}
		if key != Normalize(key) {
			t.Errorf("catalogue key %q is not normalized", key)
		}
		if c.Description == "" {
			t.Errorf("code %s has no description", key)
		}
		if c.Owner == OwnerNone && c.Recoverable {
			t.Errorf("code %s is recoverable but owned by nobody", key)
		}
	}
}
