package main

import (
	"reflect"
	"testing"
)

func TestBuildNpmUpgradeArgs(t *testing.T) {
	got := buildNpmUpgradeArgs(defaultAxonCLIPackage, defaultAxonNPMRegistry)
	want := []string{
		"i", "-g", "axon-cli@latest",
		"--prefer-online", "--force",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildNpmUpgradeArgs default = %v, want %v", got, want)
	}

	gotWithReg := buildNpmUpgradeArgs("  axon-cli@0.1.0  ", "https://registry.npmjs.org")
	wantWithReg := []string{
		"i", "-g", "axon-cli@0.1.0",
		"--prefer-online", "--force",
		"--registry=https://registry.npmjs.org",
	}
	if !reflect.DeepEqual(gotWithReg, wantWithReg) {
		t.Fatalf("buildNpmUpgradeArgs with-registry = %v, want %v", gotWithReg, wantWithReg)
	}

	gotEmptyPkg := buildNpmUpgradeArgs("", defaultAxonNPMRegistry)
	if !reflect.DeepEqual(gotEmptyPkg, want) {
		t.Fatalf("buildNpmUpgradeArgs empty pkg fallback = %v, want %v", gotEmptyPkg, want)
	}
}
