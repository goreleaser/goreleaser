package elf

import (
	"debug/elf"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/stretchr/testify/require"
)

func TestIsDynamicallyLinked(t *testing.T) {
	t.Parallel()

	t.Run("non-existent file", func(t *testing.T) {
		t.Parallel()
		require.False(t, IsDynamicallyLinked("/does/not/exist"))
	})

	for _, tc := range []struct {
		name   string
		source string
		want   bool
	}{
		{"statically linked", staticallyLinked, false},
		{"dynamically linked", dynamicallyLinked, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := createTempFile(t, tc.source)

			binPath := filepath.Join(tmp, "bin")
			cmd := exec.Command("go", "build", "-o", binPath, ".")
			cmd.Dir = tmp
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "go build failed: %s", output)

			require.Equal(t, tc.want, IsDynamicallyLinked(binPath))
		})
	}
}

func createTempFile(tb testing.TB, maingo string) string {
	tb.Helper()
	tmp := tb.TempDir()
	require.NoError(tb, os.WriteFile(filepath.Join(tmp, "main.go"), []byte(maingo), 0o644))
	require.NoError(tb, os.WriteFile(filepath.Join(tmp, "go.mod"), []byte(goMod), 0o644))
	return tmp
}

const goMod = `module test
go 1.21
`

const staticallyLinked = `package main

func main() {}
`

const dynamicallyLinked = `package main

import _ "unsafe"

// Import a libc function to force dynamic linking
//go:cgo_import_dynamic libc_puts puts "libc.so.6"

func main() {}
`

func TestInspectExecutable(t *testing.T) {
	t.Parallel()

	t.Run("missing file", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, ExecutableInfo{}, InspectExecutable(filepath.Join(t.TempDir(), "missing")))
	})

	t.Run("script", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(t.TempDir(), "script.sh")
		require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\necho hi\n"), 0o755))
		require.Equal(t, ExecutableInfo{}, InspectExecutable(p))
		require.False(t, IsDynamicallyLinked(p))
	})

	t.Run("header only static-looking ELF rejected", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(t.TempDir(), "header-only")
		testlib.WriteHeaderOnlyELF(t, p)
		require.Equal(t, ExecutableInfo{}, InspectExecutable(p))
		require.False(t, IsDynamicallyLinked(p))
	})

	t.Run("truncated ELF", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(t.TempDir(), "truncated")
		testlib.WriteStaticELF(t, p, "amd64")
		raw, err := os.ReadFile(p)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(p, raw[:len(raw)-8], 0o755))
		require.Equal(t, ExecutableInfo{}, InspectExecutable(p))
	})

	cases := []struct {
		name string
		opts testlib.ELFOptions
		want ExecutableInfo
	}{
		{
			name: "static amd64 ET_EXEC",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_EXEC, IncludeText: true},
			want: ExecutableInfo{Executable: true, GOARCH: "amd64", Linkage: LinkageStatic},
		},
		{
			name: "static arm64 ET_EXEC with GNU OSABI",
			opts: testlib.ELFOptions{GOARCH: "arm64", Type: elf.ET_EXEC, OSABI: elf.ELFOSABI_LINUX, IncludeText: true},
			want: ExecutableInfo{Executable: true, GOARCH: "arm64", Linkage: LinkageStatic},
		},
		{
			name: "static arm ELF32",
			opts: testlib.ELFOptions{GOARCH: "arm", Type: elf.ET_EXEC, IncludeText: true},
			want: ExecutableInfo{Executable: true, GOARCH: "arm", Linkage: LinkageStatic},
		},
		{
			name: "GNU ET_EXEC amd64",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_EXEC, Interpreter: "/lib64/ld-linux-x86-64.so.2"},
			want: ExecutableInfo{Executable: true, GOARCH: "amd64", Linkage: LinkageDynamicGNU, Interpreter: "/lib64/ld-linux-x86-64.so.2"},
		},
		{
			name: "GNU PIE amd64 multiarch stripped",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, Interpreter: "/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2", OmitSections: true},
			want: ExecutableInfo{Executable: true, GOARCH: "amd64", Linkage: LinkageDynamicGNU, Interpreter: "/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2"},
		},
		{
			name: "musl PIE amd64",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, Interpreter: "/lib/ld-musl-x86_64.so.1"},
			want: ExecutableInfo{Executable: true, GOARCH: "amd64", Linkage: LinkageDynamicMusl, Interpreter: "/lib/ld-musl-x86_64.so.1"},
		},
		{
			name: "GNU arm softfloat",
			opts: testlib.ELFOptions{GOARCH: "arm", Type: elf.ET_DYN, Interpreter: "/lib/ld-linux.so.3"},
			want: ExecutableInfo{Executable: true, GOARCH: "arm", Linkage: LinkageDynamicGNU, Interpreter: "/lib/ld-linux.so.3", ARMFloatABI: "softfloat"},
		},
		{
			name: "GNU arm hardfloat",
			opts: testlib.ELFOptions{GOARCH: "arm", Type: elf.ET_DYN, Interpreter: "/lib/ld-linux-armhf.so.3"},
			want: ExecutableInfo{Executable: true, GOARCH: "arm", Linkage: LinkageDynamicGNU, Interpreter: "/lib/ld-linux-armhf.so.3", ARMFloatABI: "hardfloat"},
		},
		{
			name: "musl arm softfloat",
			opts: testlib.ELFOptions{GOARCH: "arm", Type: elf.ET_DYN, Interpreter: "/lib/ld-musl-arm.so.1"},
			want: ExecutableInfo{Executable: true, GOARCH: "arm", Linkage: LinkageDynamicMusl, Interpreter: "/lib/ld-musl-arm.so.1", ARMFloatABI: "softfloat"},
		},
		{
			name: "musl arm hardfloat",
			opts: testlib.ELFOptions{GOARCH: "arm", Type: elf.ET_DYN, Interpreter: "/lib/ld-musl-armhf.so.1"},
			want: ExecutableInfo{Executable: true, GOARCH: "arm", Linkage: LinkageDynamicMusl, Interpreter: "/lib/ld-musl-armhf.so.1", ARMFloatABI: "hardfloat"},
		},
		{
			name: "GNU 386 lib32",
			opts: testlib.ELFOptions{GOARCH: "386", Type: elf.ET_DYN, Interpreter: "/lib32/ld-linux.so.2"},
			want: ExecutableInfo{Executable: true, GOARCH: "386", Linkage: LinkageDynamicGNU, Interpreter: "/lib32/ld-linux.so.2"},
		},
		{
			name: "GNU mips32 in /lib",
			opts: testlib.ELFOptions{GOARCH: "mips", Type: elf.ET_DYN, Interpreter: "/lib/ld.so.1"},
			want: ExecutableInfo{Executable: true, GOARCH: "mips", Linkage: LinkageDynamicGNU, Interpreter: "/lib/ld.so.1"},
		},
		{
			name: "GNU mips32 in /lib64 rejected as unsupported",
			opts: testlib.ELFOptions{GOARCH: "mips", Type: elf.ET_DYN, Interpreter: "/lib64/ld.so.1"},
			want: ExecutableInfo{Executable: true, GOARCH: "mips", Linkage: LinkageDynamicUnsupported, Interpreter: "/lib64/ld.so.1"},
		},
		{
			name: "GNU mips64 in /lib64",
			opts: testlib.ELFOptions{GOARCH: "mips64", Type: elf.ET_DYN, Interpreter: "/lib64/ld.so.1"},
			want: ExecutableInfo{Executable: true, GOARCH: "mips64", Linkage: LinkageDynamicGNU, Interpreter: "/lib64/ld.so.1"},
		},
		{
			name: "GNU mips64 in /lib rejected as unsupported",
			opts: testlib.ELFOptions{GOARCH: "mips64", Type: elf.ET_DYN, Interpreter: "/lib/ld.so.1"},
			want: ExecutableInfo{Executable: true, GOARCH: "mips64", Linkage: LinkageDynamicUnsupported, Interpreter: "/lib/ld.so.1"},
		},
		{
			name: "custom uClibc interpreter",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, Interpreter: "/lib/ld-uClibc.so.0"},
			want: ExecutableInfo{Executable: true, GOARCH: "amd64", Linkage: LinkageDynamicUnsupported, Interpreter: "/lib/ld-uClibc.so.0"},
		},
		{
			name: "mismatched loader arch (arm64 loader in amd64 binary)",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, Interpreter: "/lib/ld-linux-aarch64.so.1"},
			want: ExecutableInfo{Executable: true, GOARCH: "amd64", Linkage: LinkageDynamicUnsupported, Interpreter: "/lib/ld-linux-aarch64.so.1"},
		},
		{
			name: "misleading loader path (lookalike dir)",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, Interpreter: "/opt/ld-musl-x86_64.so.1"},
			want: ExecutableInfo{Executable: true, GOARCH: "amd64", Linkage: LinkageDynamicUnsupported, Interpreter: "/opt/ld-musl-x86_64.so.1"},
		},
		{
			name: "misleading uppercase loader name",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, Interpreter: "/lib64/LD-LINUX-X86-64.SO.2"},
			want: ExecutableInfo{Executable: true, GOARCH: "amd64", Linkage: LinkageDynamicUnsupported, Interpreter: "/lib64/LD-LINUX-X86-64.SO.2"},
		},
		{
			name: "interpreter without NUL terminator",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, Interpreter: "/lib64/ld-linux-x86-64.so.2", NoNullInterp: true},
			want: ExecutableInfo{},
		},
		{
			name: "interpreter with embedded NUL",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, RawInterp: []byte("/lib64/ld-linux-x86-64.so.2\x00extra\x00")},
			want: ExecutableInfo{},
		},
		{
			name: "interpreter overflow > 4096 bytes",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, Interpreter: "/" + strings.Repeat("a", 4100)},
			want: ExecutableInfo{},
		},
		{
			name: "duplicate PT_INTERP",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, Interpreter: "/lib64/ld-linux-x86-64.so.2", DuplicateInter: true},
			want: ExecutableInfo{},
		},
		{
			name: "PT_DYNAMIC without interpreter",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_EXEC, HasDynamic: true, IncludeText: true},
			want: ExecutableInfo{GOARCH: "amd64", Linkage: LinkageUnknown},
		},
		{
			name: "ET_DYN without interpreter (DSO / static PIE)",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_DYN, IncludeText: true},
			want: ExecutableInfo{GOARCH: "amd64", Linkage: LinkageUnknown},
		},
		{
			name: "ET_REL object",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_REL, IncludeText: true},
			want: ExecutableInfo{},
		},
		{
			name: "zero entry point",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_EXEC, ZeroEntry: true, IncludeText: true},
			want: ExecutableInfo{},
		},
		{
			name: "class/machine mismatch (ELF32 with EM_X86_64)",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_EXEC, OverrideClass: elf.ELFCLASS32, IncludeText: true},
			want: ExecutableInfo{},
		},
		{
			name: "synthetic UPX section marker disqualifies static",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_EXEC, IncludeText: true, ExtraSections: []string{"UPX0", "UPX1"}},
			want: ExecutableInfo{GOARCH: "amd64", Linkage: LinkageUnknown},
		},
		{
			name: "synthetic UPX! trailer marker disqualifies static",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_EXEC, IncludeText: true, TrailerBytes: []byte("UPX!pack")},
			want: ExecutableInfo{GOARCH: "amd64", Linkage: LinkageUnknown},
		},
		{
			name: "static ET_EXEC without sections is unknown",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_EXEC, OmitSections: true},
			want: ExecutableInfo{GOARCH: "amd64", Linkage: LinkageUnknown},
		},
		{
			name: "static ET_EXEC with .dynamic section is unknown",
			opts: testlib.ELFOptions{GOARCH: "amd64", Type: elf.ET_EXEC, IncludeText: true, ExtraSections: []string{".dynamic"}},
			want: ExecutableInfo{GOARCH: "amd64", Linkage: LinkageUnknown},
		},
		{
			name: "GNU ELF with compressed debug section whose expanded size exceeds EOF",
			opts: testlib.ELFOptions{
				GOARCH:              "amd64",
				Type:                elf.ET_DYN,
				Interpreter:         "/lib64/ld-linux-x86-64.so.2",
				HasDynamic:          true,
				CompressedDebugSize: 16384,
			},
			want: ExecutableInfo{
				Executable:  true,
				GOARCH:      "amd64",
				Linkage:     LinkageDynamicGNU,
				Interpreter: "/lib64/ld-linux-x86-64.so.2",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := filepath.Join(t.TempDir(), "bin")
			testlib.WriteELF(t, p, tc.opts)
			require.Equal(t, tc.want, InspectExecutable(p))
		})
	}
}
