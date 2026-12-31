package app

import "testing"

func TestUpperKeepsWholeCharacters(t *testing.T) {
	for in, want := range map[string]string{"": "", "the file": "The file", "“a” is taken": "“a” is taken", "équipe": "Équipe"} {
		if got := upper(in); got != want {
			t.Errorf("%q became %q", in, got)
		}
	}
}
