package aur

import (
	"reflect"
	"testing"
)

func TestIsValidPackageName(t *testing.T) {
	valid := []string{
		"neovim",
		"git",
		"gtk+3",
		"libsigc++",
		"gcc@11",
		"clang@14",
		"python-pip",
		"lib32-glibc",
		"a.b-c_d+e@f",
	}

	for _, name := range valid {
		if !isValidPackageName(name) {
			t.Errorf("expected %q to be valid AUR package name, got false", name)
		}
	}

	invalid := []string{
		"",
		".",
		"..",
		"-Syu",
		"-foo",
		".hidden",
		"foo..bar",
		"../escaped",
		"foo bar",
		"foo;rm",
		"foo/bar",
		"foo*bar",
		"foo$bar",
	}

	for _, name := range invalid {
		if isValidPackageName(name) {
			t.Errorf("expected %q to be invalid AUR package name, got true", name)
		}
	}
}

func TestMakepkgArgs(t *testing.T) {
	contains := func(args []string, want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}

	if got, want := makepkgArgs(false), []string{"-si", "--needed", "--noconfirm"}; !reflect.DeepEqual(got, want) {
		t.Errorf("makepkgArgs(false) = %v, want %v (default keeps --needed)", got, want)
	}
	forceArgs := makepkgArgs(true)
	if want := []string{"-si", "--force", "--noconfirm"}; !reflect.DeepEqual(forceArgs, want) {
		t.Errorf("makepkgArgs(true) = %v, want %v (--force forces rebuild/reinstall of same-pkgver archive)", forceArgs, want)
	}
	if !contains(forceArgs, "--force") {
		t.Errorf("makepkgArgs(true) = %v, want --force present", forceArgs)
	}
	if contains(forceArgs, "--needed") {
		t.Errorf("makepkgArgs(true) = %v, want --needed absent (it would skip the reinstall)", forceArgs)
	}
}

func TestInstallAUR_InvalidName(t *testing.T) {
	err := InstallAUR("invalid package name with spaces", BuildOptions{})
	if err == nil {
		t.Fatalf("expected error for invalid package name, got nil")
	}
}
