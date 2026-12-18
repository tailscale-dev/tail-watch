package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const maxTrackedFileSize = 1 << 20

// TestNoCommittedBinaries fails when git tracks a compiled program or any file
// over maxTrackedFileSize. A 29 MB collector binary reached main that way.
func TestNoCommittedBinaries(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	if _, err := os.Stat(filepath.Join(root, ".git")); errors.Is(err, fs.ErrNotExist) {
		t.Skip("not a git checkout")
	}
	out, err := exec.CommandContext(t.Context(), "git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	tracked := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	if len(tracked) < 2 {
		t.Fatalf("git ls-files listed %d files", len(tracked))
	}
	for _, name := range tracked {
		path := filepath.Join(root, filepath.FromSlash(name))
		info, statErr := os.Lstat(path)
		if errors.Is(statErr, fs.ErrNotExist) {
			continue
		}
		if statErr != nil {
			t.Fatal(statErr)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if problem := trackedFileProblem(content); problem != "" {
			t.Errorf("%s %s", name, problem)
		}
	}
}

func TestTrackedFileProblem(t *testing.T) {
	t.Parallel()
	const tooBig = "is over 1 MiB"
	compiled := func(format string) string {
		return "is a compiled " + format + " file: git rm it and add it to .gitignore"
	}
	for name, tt := range map[string]struct {
		content string
		want    string
	}{
		"elf":             {"\x7fELF\x02\x01\x01", compiled("ELF")},
		"mach-o 64-bit":   {"\xcf\xfa\xed\xfe\x07", compiled("Mach-O")},
		"mach-o fat":      {"\xca\xfe\xba\xbe\x00", compiled("Mach-O")},
		"windows":         {"MZ\x90\x00\x03", compiled("Windows PE")},
		"archive":         {"!<arch>\n", compiled("ar archive")},
		"wasm":            {"\x00asm\x01", compiled("WebAssembly")},
		"text opening MZ": {"MZ is a country code\n", ""},
		"png":             {"\x89PNG\r\n\x1a\n", ""},
		"script":          {"#!/usr/bin/env bash\n", ""},
		"empty":           {"", ""},
		"at the limit":    {strings.Repeat("a", maxTrackedFileSize), ""},
		"over the limit":  {strings.Repeat("a", maxTrackedFileSize+1), tooBig},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := trackedFileProblem([]byte(tt.content)); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func trackedFileProblem(content []byte) string {
	if format := executableFormat(content); format != "" {
		return "is a compiled " + format + " file: git rm it and add it to .gitignore"
	}
	if len(content) > maxTrackedFileSize {
		return "is over 1 MiB"
	}
	return ""
}

// executableFormat names the compiled format content starts with, or "". The
// two-byte Windows magic also needs a NUL, since text can start with "MZ".
func executableFormat(content []byte) string {
	for _, f := range []struct{ magic, name string }{
		{"\x7fELF", "ELF"},
		{"\xfe\xed\xfa\xce", "Mach-O"},
		{"\xfe\xed\xfa\xcf", "Mach-O"},
		{"\xce\xfa\xed\xfe", "Mach-O"},
		{"\xcf\xfa\xed\xfe", "Mach-O"},
		{"\xca\xfe\xba\xbe", "Mach-O"},
		{"!<arch>\n", "ar archive"},
		{"\x00asm", "WebAssembly"},
	} {
		if bytes.HasPrefix(content, []byte(f.magic)) {
			return f.name
		}
	}
	if bytes.HasPrefix(content, []byte("MZ")) && bytes.IndexByte(content, 0) >= 0 {
		return "Windows PE"
	}
	return ""
}
