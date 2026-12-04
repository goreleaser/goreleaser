package testlib

import (
	"bytes"
	"compress/zlib"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// ELFOptions configures a synthetic Linux ELF fixture for tests.
type ELFOptions struct {
	GOARCH              string
	Type                elf.Type // defaults to ET_EXEC
	OSABI               elf.OSABI
	Interpreter         string
	NoNullInterp        bool
	RawInterp           []byte
	HasDynamic          bool
	IncludeText         bool
	OmitSections        bool
	ExtraSections       []string
	CompressedDebugSize uint64
	TrailerBytes        []byte
	ZeroEntry           bool
	OverrideClass       elf.Class
	OverrideData        elf.Data
	OverrideMach        elf.Machine
	DuplicateInter      bool
}

// WriteStaticELF writes a valid minimal static Linux ELF executable for the
// given GOARCH (default "amd64") to path.
func WriteStaticELF(tb testing.TB, path, goarch string) {
	tb.Helper()
	if goarch == "" {
		goarch = "amd64"
	}
	WriteELF(tb, path, ELFOptions{
		GOARCH:      goarch,
		Type:        elf.ET_EXEC,
		IncludeText: true,
	})
}

// WriteDynamicELF writes a valid minimal dynamic Linux ELF executable for the
// given GOARCH (default "amd64") and program interpreter to path.
func WriteDynamicELF(tb testing.TB, path, goarch, interpreter string) {
	tb.Helper()
	if goarch == "" {
		goarch = "amd64"
	}
	WriteELF(tb, path, ELFOptions{
		GOARCH:      goarch,
		Type:        elf.ET_DYN,
		Interpreter: interpreter,
		HasDynamic:  true,
	})
}

// WriteSharedObjectELF writes a valid minimal interpreter-less ET_DYN ELF
// (shared object / static PIE shape) for the given GOARCH to path.
func WriteSharedObjectELF(tb testing.TB, path, goarch string) {
	tb.Helper()
	if goarch == "" {
		goarch = "amd64"
	}
	WriteELF(tb, path, ELFOptions{
		GOARCH:      goarch,
		Type:        elf.ET_DYN,
		IncludeText: true,
	})
}

// WriteHeaderOnlyELF writes a header-only ET_EXEC ELF with zero entry and zero
// program headers (a regression fixture for naive static-ELF checks).
func WriteHeaderOnlyELF(tb testing.TB, path string) {
	tb.Helper()
	var buf bytes.Buffer
	w := func(v any) {
		if err := binary.Write(&buf, binary.LittleEndian, v); err != nil {
			tb.Fatal(err)
		}
	}
	buf.Write([]byte{0x7f, 'E', 'L', 'F', byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT), 0, 0, 0, 0, 0, 0, 0, 0, 0})
	w(uint16(elf.ET_EXEC))
	w(uint16(elf.EM_X86_64))
	w(uint32(elf.EV_CURRENT))
	w(uint64(0))  // entry
	w(uint64(64)) // phoff
	w(uint64(0))  // shoff
	w(uint32(0))  // flags
	w(uint16(64)) // ehsize
	w(uint16(56)) // phentsize
	w(uint16(0))  // phnum
	w(uint16(0))  // shentsize
	w(uint16(0))  // shnum
	w(uint16(0))  // shstrndx
	if err := os.WriteFile(path, buf.Bytes(), 0o755); err != nil {
		tb.Fatal(err)
	}
}

// WriteELF writes a deterministic synthetic ELF file matching opts to path.
func WriteELF(tb testing.TB, path string, opts ELFOptions) {
	tb.Helper()
	if opts.GOARCH == "" {
		opts.GOARCH = "amd64"
	}
	if opts.Type == 0 {
		opts.Type = elf.ET_EXEC
	}

	class, data, mach := archELFParams(tb, opts.GOARCH)
	if opts.OverrideClass != 0 {
		class = opts.OverrideClass
	}
	if opts.OverrideData != 0 {
		data = opts.OverrideData
	}
	if opts.OverrideMach != 0 {
		mach = opts.OverrideMach
	}

	var bo binary.ByteOrder = binary.LittleEndian
	if data == elf.ELFDATA2MSB {
		bo = binary.BigEndian
	}

	var interpBytes []byte
	switch {
	case len(opts.RawInterp) > 0:
		interpBytes = append([]byte(nil), opts.RawInterp...)
	case opts.Interpreter != "":
		interpBytes = []byte(opts.Interpreter)
		if !opts.NoNullInterp {
			interpBytes = append(interpBytes, 0)
		}
	}

	is64 := class == elf.ELFCLASS64
	ehsize := uint64(52)
	phentsize := uint64(32)
	shentsize := uint64(40)
	if is64 {
		ehsize = 64
		phentsize = 56
		shentsize = 64
	}

	type progSpec struct {
		ptype  elf.ProgType
		flags  elf.ProgFlag
		off    uint64
		vaddr  uint64
		filesz uint64
		memsz  uint64
	}

	// Build payload regions placed after headers.
	numProgs := 1 // PT_LOAD
	if len(interpBytes) > 0 {
		numProgs++
		if opts.DuplicateInter {
			numProgs++
		}
	}
	if opts.HasDynamic {
		numProgs++
	}

	phoff := ehsize
	dataOff := phoff + uint64(numProgs)*phentsize
	// Align dataOff to 16 bytes for cleanliness.
	if rem := dataOff % 16; rem != 0 {
		dataOff += 16 - rem
	}

	const baseVaddr = uint64(0x400000)
	textOff := dataOff
	textVaddr := baseVaddr + textOff
	textBytes := []byte{0x90, 0x90, 0x90, 0xc3} // nop; nop; nop; ret

	curOff := textOff + uint64(len(textBytes))
	var interpOff uint64
	if len(interpBytes) > 0 {
		interpOff = curOff
		curOff += uint64(len(interpBytes))
	}
	var dynOff uint64
	dynBytes := make([]byte, 16)
	if opts.HasDynamic {
		dynOff = curOff
		curOff += uint64(len(dynBytes))
	}

	loadEnd := curOff

	// Build section string table & sections if requested.
	var shstrtab bytes.Buffer
	shstrtab.WriteByte(0)
	addStr := func(s string) uint32 {
		off := uint32(shstrtab.Len())
		shstrtab.WriteString(s)
		shstrtab.WriteByte(0)
		return off
	}

	type secSpec struct {
		nameOff uint32
		stype   elf.SectionType
		flags   elf.SectionFlag
		addr    uint64
		off     uint64
		size    uint64
	}

	var secs []secSpec
	var shstrOff uint64
	var shoff uint64
	var shstrndx uint16
	var compDebugOff uint64
	var compDebugBytes []byte

	includeSecs := !opts.OmitSections && (opts.IncludeText || len(opts.ExtraSections) > 0 || opts.CompressedDebugSize > 0)
	if includeSecs {
		secs = append(secs, secSpec{}) // SHT_NULL
		if opts.IncludeText {
			secs = append(secs, secSpec{
				nameOff: addStr(".text"),
				stype:   elf.SHT_PROGBITS,
				flags:   elf.SHF_ALLOC | elf.SHF_EXECINSTR,
				addr:    textVaddr,
				off:     textOff,
				size:    uint64(len(textBytes)),
			})
		}
		for _, name := range opts.ExtraSections {
			st := elf.SHT_PROGBITS
			switch name {
			case ".dynamic":
				st = elf.SHT_DYNAMIC
			case ".dynsym":
				st = elf.SHT_DYNSYM
			}
			secs = append(secs, secSpec{
				nameOff: addStr(name),
				stype:   st,
				flags:   elf.SHF_ALLOC,
				addr:    textVaddr,
				off:     textOff,
				size:    uint64(len(textBytes)),
			})
		}
		if opts.CompressedDebugSize > 0 {
			var cbuf bytes.Buffer
			if is64 {
				if err := binary.Write(&cbuf, bo, elf.Chdr64{
					Type:      uint32(elf.COMPRESS_ZLIB),
					Size:      opts.CompressedDebugSize,
					Addralign: 1,
				}); err != nil {
					tb.Fatal(err)
				}
			} else {
				if err := binary.Write(&cbuf, bo, elf.Chdr32{
					Type:      uint32(elf.COMPRESS_ZLIB),
					Size:      uint32(opts.CompressedDebugSize),
					Addralign: 1,
				}); err != nil {
					tb.Fatal(err)
				}
			}
			zw := zlib.NewWriter(&cbuf)
			if _, err := zw.Write(bytes.Repeat([]byte{0x42}, int(opts.CompressedDebugSize))); err != nil {
				tb.Fatal(err)
			}
			if err := zw.Close(); err != nil {
				tb.Fatal(err)
			}
			compDebugBytes = cbuf.Bytes()
			compDebugOff = curOff
			curOff += uint64(len(compDebugBytes))
			secs = append(secs, secSpec{
				nameOff: addStr(".debug_info"),
				stype:   elf.SHT_PROGBITS,
				flags:   elf.SHF_COMPRESSED,
				off:     compDebugOff,
				size:    uint64(len(compDebugBytes)),
			})
		}
		shstrNameOff := addStr(".shstrtab")
		shstrOff = curOff
		curOff += uint64(shstrtab.Len())
		shstrndx = uint16(len(secs))
		secs = append(secs, secSpec{
			nameOff: shstrNameOff,
			stype:   elf.SHT_STRTAB,
			off:     shstrOff,
			size:    uint64(shstrtab.Len()),
		})
		if rem := curOff % 8; rem != 0 {
			curOff += 8 - rem
		}
		shoff = curOff
	}

	progs := make([]progSpec, 0, numProgs)
	progs = append(progs, progSpec{
		ptype:  elf.PT_LOAD,
		flags:  elf.PF_R | elf.PF_X,
		off:    0,
		vaddr:  baseVaddr,
		filesz: loadEnd,
		memsz:  loadEnd,
	})
	if len(interpBytes) > 0 {
		p := progSpec{
			ptype:  elf.PT_INTERP,
			flags:  elf.PF_R,
			off:    interpOff,
			vaddr:  baseVaddr + interpOff,
			filesz: uint64(len(interpBytes)),
			memsz:  uint64(len(interpBytes)),
		}
		progs = append(progs, p)
		if opts.DuplicateInter {
			progs = append(progs, p)
		}
	}
	if opts.HasDynamic {
		progs = append(progs, progSpec{
			ptype:  elf.PT_DYNAMIC,
			flags:  elf.PF_R | elf.PF_W,
			off:    dynOff,
			vaddr:  baseVaddr + dynOff,
			filesz: uint64(len(dynBytes)),
			memsz:  uint64(len(dynBytes)),
		})
	}

	entry := textVaddr
	if opts.ZeroEntry {
		entry = 0
	}

	var buf bytes.Buffer
	w := func(v any) {
		if err := binary.Write(&buf, bo, v); err != nil {
			tb.Fatal(err)
		}
	}
	padTo := func(off uint64) {
		for uint64(buf.Len()) < off {
			buf.WriteByte(0)
		}
	}

	// ELF ident
	buf.Write([]byte{
		0x7f, 'E', 'L', 'F',
		byte(class),
		byte(data),
		byte(elf.EV_CURRENT),
		byte(opts.OSABI),
		0, 0, 0, 0, 0, 0, 0, 0,
	})
	w(uint16(opts.Type))
	w(uint16(mach))
	w(uint32(elf.EV_CURRENT))
	if is64 {
		w(entry)
		w(phoff)
		w(shoff)
		w(uint32(0)) // flags
		w(uint16(ehsize))
		w(uint16(phentsize))
		w(uint16(len(progs)))
		w(uint16(shentsize))
		w(uint16(len(secs)))
		w(shstrndx)
	} else {
		w(uint32(entry))
		w(uint32(phoff))
		w(uint32(shoff))
		w(uint32(0)) // flags
		w(uint16(ehsize))
		w(uint16(phentsize))
		w(uint16(len(progs)))
		w(uint16(shentsize))
		w(uint16(len(secs)))
		w(shstrndx)
	}

	// Program headers
	padTo(phoff)
	for _, p := range progs {
		if is64 {
			w(uint32(p.ptype))
			w(uint32(p.flags))
			w(p.off)
			w(p.vaddr)
			w(p.vaddr) // paddr
			w(p.filesz)
			w(p.memsz)
			w(uint64(0x1000)) // align
		} else {
			w(uint32(p.ptype))
			w(uint32(p.off))
			w(uint32(p.vaddr))
			w(uint32(p.vaddr)) // paddr
			w(uint32(p.filesz))
			w(uint32(p.memsz))
			w(uint32(p.flags))
			w(uint32(0x1000)) // align
		}
	}

	// Payload
	padTo(textOff)
	buf.Write(textBytes)
	if len(interpBytes) > 0 {
		padTo(interpOff)
		buf.Write(interpBytes)
	}
	if opts.HasDynamic {
		padTo(dynOff)
		buf.Write(dynBytes)
	}
	if includeSecs {
		if len(compDebugBytes) > 0 {
			padTo(compDebugOff)
			buf.Write(compDebugBytes)
		}
		padTo(shstrOff)
		buf.Write(shstrtab.Bytes())
		padTo(shoff)
		for _, s := range secs {
			if is64 {
				w(s.nameOff)
				w(uint32(s.stype))
				w(uint64(s.flags))
				w(s.addr)
				w(s.off)
				w(s.size)
				w(uint32(0)) // link
				w(uint32(0)) // info
				w(uint64(1)) // addralign
				w(uint64(0)) // entsize
			} else {
				w(s.nameOff)
				w(uint32(s.stype))
				w(uint32(s.flags))
				w(uint32(s.addr))
				w(uint32(s.off))
				w(uint32(s.size))
				w(uint32(0)) // link
				w(uint32(0)) // info
				w(uint32(1)) // addralign
				w(uint32(0)) // entsize
			}
		}
	}
	if len(opts.TrailerBytes) > 0 {
		buf.Write(opts.TrailerBytes)
	}

	if err := os.WriteFile(path, buf.Bytes(), 0o755); err != nil {
		tb.Fatal(err)
	}
}

func archELFParams(tb testing.TB, goarch string) (elf.Class, elf.Data, elf.Machine) {
	tb.Helper()
	switch goarch {
	case "386":
		return elf.ELFCLASS32, elf.ELFDATA2LSB, elf.EM_386
	case "amd64":
		return elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_X86_64
	case "arm":
		return elf.ELFCLASS32, elf.ELFDATA2LSB, elf.EM_ARM
	case "arm64":
		return elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_AARCH64
	case "riscv64":
		return elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_RISCV
	case "loong64":
		return elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_LOONGARCH
	case "s390x":
		return elf.ELFCLASS64, elf.ELFDATA2MSB, elf.EM_S390
	case "ppc64":
		return elf.ELFCLASS64, elf.ELFDATA2MSB, elf.EM_PPC64
	case "ppc64le":
		return elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_PPC64
	case "mips":
		return elf.ELFCLASS32, elf.ELFDATA2MSB, elf.EM_MIPS
	case "mipsle":
		return elf.ELFCLASS32, elf.ELFDATA2LSB, elf.EM_MIPS
	case "mips64":
		return elf.ELFCLASS64, elf.ELFDATA2MSB, elf.EM_MIPS
	case "mips64le":
		return elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_MIPS
	default:
		tb.Fatalf("unsupported test ELF GOARCH %q", goarch)
		return 0, 0, 0
	}
}

// WriteFakeCopyScript creates a cross-platform executable script in tb.TempDir()
// that copies srcPath to destPath (creating parent directories as needed).
// If versionOutput is non-empty and the first argument is "--version", the
// script prints versionOutput and exits 0 instead.
func WriteFakeCopyScript(tb testing.TB, name, srcPath, destPath, versionOutput string) string {
	tb.Helper()
	dir := tb.TempDir()
	if runtime.GOOS == "windows" {
		scriptPath := filepath.Join(dir, name+".bat")
		var b bytes.Buffer
		b.WriteString("@echo off\r\n")
		if versionOutput != "" {
			fmt.Fprintf(&b, "if \"%%1\"==\"--version\" (\r\n  echo %s\r\n  exit /b 0\r\n)\r\n", versionOutput)
		}
		fmt.Fprintf(&b, "if not exist %q mkdir %q\r\n", filepath.Dir(destPath), filepath.Dir(destPath))
		fmt.Fprintf(&b, "copy /Y %q %q >nul\r\n", srcPath, destPath)
		if err := os.WriteFile(scriptPath, b.Bytes(), 0o755); err != nil {
			tb.Fatal(err)
		}
		return scriptPath
	}

	scriptPath := filepath.Join(dir, name)
	var b bytes.Buffer
	b.WriteString("#!/bin/sh\nset -e\n")
	if versionOutput != "" {
		fmt.Fprintf(&b, "if [ \"$1\" = \"--version\" ]; then\n  echo %q\n  exit 0\nfi\n", versionOutput)
	}
	fmt.Fprintf(&b, "mkdir -p %q\n", filepath.Dir(destPath))
	fmt.Fprintf(&b, "cp %q %q\n", srcPath, destPath)
	if err := os.WriteFile(scriptPath, b.Bytes(), 0o755); err != nil {
		tb.Fatal(err)
	}
	return scriptPath
}
