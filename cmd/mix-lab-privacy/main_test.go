package main

import "testing"

func TestPrivacyRequiresExplicitTargetBeforeAuthentication(t *testing.T) {
	for _, args := range [][2]string{{"", ""}, {"1111111111111111111111", ""}, {"bad", "Example"}} {
		if err := run(args[0], args[1], false); err == nil {
			t.Fatal("accepted unspecified target")
		}
	}
}
