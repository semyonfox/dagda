package pricing

import "testing"

func TestNormalizeStripsTransportAndLeavesTheModel(t *testing.T) {
	cases := map[string]string{
		"OpenRouter/Moonshotai/Kimi-K2":     "kimi-k2",
		"accounts/fireworks/models/llama-3": "llama-3",
		"models/gpt-5:latest":               "gpt-5",
		"gpt-5:20260301":                    "gpt-5",
		"gpt-5-latest":                      "gpt-5",
		"gpt-5:beta":                        "gpt-5:beta",
		"  M1  ":                            "m1",
		"000 :0":                            "000",
		"vendor/ model:12":                  "model",
		"foo-latest-latest":                 "foo",
		"":                                  "",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
		if again := Normalize(want); again != want {
			t.Errorf("Normalize is not stable on %q: %q", want, again)
		}
	}
}

func TestQuantSuffixUsesTheBaseCardOnlyWhenThatModelExists(t *testing.T) {
	tbl := &Table{
		Models:     map[string]*Model{"m1": {ID: "m1"}},
		ByProvider: map[string]*Model{},
		Aliases:    map[string]string{},
	}
	if got, aliased := tbl.Canonical("m1-q4_k_m", ""); got != "m1" || !aliased {
		t.Fatalf("quantised = %q aliased=%v", got, aliased)
	}
	if got, aliased := tbl.Canonical("other-q4_k_m", ""); got != "other-q4_k_m" || aliased {
		t.Fatalf("unknown quantised model collapsed to %q aliased=%v", got, aliased)
	}
	if got, aliased := tbl.Canonical("local:7b", ""); got != "local:7b" || aliased {
		t.Fatalf("size tag = %q aliased=%v", got, aliased)
	}
}

func FuzzNormalizeIsStable(f *testing.F) {
	f.Add("openrouter/moonshotai/kimi-k2:latest")
	f.Add("models/gpt-5:20260301")
	f.Add("")
	f.Fuzz(func(t *testing.T, name string) {
		once := Normalize(name)
		if Normalize(once) != once {
			t.Fatalf("Normalize(%q) = %q, second pass %q", name, once, Normalize(once))
		}
	})
}
