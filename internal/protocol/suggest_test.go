package protocol

import "testing"

func TestSearchOpSuggestIsFour(t *testing.T) {
	if SearchOpSuggest != 4 {
		t.Fatalf("SearchOpSuggest is %d, want 4", SearchOpSuggest)
	}
}

func TestParseSuggestWithText(t *testing.T) {
	in := Command{ID: CmdSearch, SearchOp: SearchOpSuggest, Text: "daft pu"}
	got, err := ParseCommand(EncodeCommand(in))
	if err != nil || got != in {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestParseSuggestRefusals(t *testing.T) {
	for name, c := range map[string]Command{
		"an item":    {ID: CmdSearch, SearchOp: SearchOpSuggest, Item: 1, Text: "x"},
		"empty text": {ID: CmdSearch, SearchOp: SearchOpSuggest},
	} {
		if got, err := ParseCommand(EncodeCommand(c)); err == nil {
			t.Errorf("%s: parsed as %+v, want an error", name, got)
		}
	}
	// An empty query still clears: that stays Query's job.
	if _, err := ParseCommand(EncodeCommand(Command{ID: CmdSearch, SearchOp: SearchOpQuery})); err != nil {
		t.Errorf("empty query refused: %v", err)
	}
}
