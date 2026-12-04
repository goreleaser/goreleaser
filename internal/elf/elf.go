// Package elf helps handling ELF files.
package elf

import (
	"bytes"
	"debug/elf"
	"io"
	"math"
	"os"
	"path"
	"slices"
	"strings"
)

const (
	maxInterpLen   = 4096
	upxScanWindow  = 4096
	elf32HdrSize   = 52
	elf64HdrSize   = 64
	elf32PhentSize = 32
	elf64PhentSize = 56
	elf32ShentSize = 40
	elf64ShentSize = 64
)

// Linkage describes the verified native loader linkage of an ELF executable.
type Linkage uint8

const (
	LinkageUnknown Linkage = iota
	LinkageStatic
	LinkageDynamicGNU
	LinkageDynamicMusl
	LinkageDynamicUnsupported
)

// ExecutableInfo holds verified ELF executable inspection results.
type ExecutableInfo struct {
	Executable  bool
	GOARCH      string
	Linkage     Linkage
	Interpreter string
	ARMFloatABI string
}

// IsDynamicallyLinked checks if the given binary is dynamically linked.
// It returns true if the binary is an ELF file with a PT_INTERP segment,
// which indicates it needs a dynamic linker.
// For non-ELF files (e.g., macOS, Windows), it returns false.
func IsDynamicallyLinked(path string) bool {
	f, err := elf.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	return slices.ContainsFunc(f.Progs, func(prog *elf.Prog) bool {
		return prog.Type == elf.PT_INTERP
	})
}

// InspectExecutable inspects a regular file for verified Linux ELF executable
// structure and native loader linkage. Any read or structural validation error
// returns a zero ExecutableInfo rather than assuming static linkage.
func InspectExecutable(filePath string) ExecutableInfo {
	lst, err := os.Lstat(filePath)
	if err != nil || !lst.Mode().IsRegular() {
		return ExecutableInfo{}
	}

	f, err := os.Open(filePath)
	if err != nil {
		return ExecutableInfo{}
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() < elf32HdrSize {
		return ExecutableInfo{}
	}
	size := uint64(st.Size())

	ef, err := elf.NewFile(f)
	if err != nil {
		return ExecutableInfo{}
	}
	defer ef.Close()

	if ef.Version != elf.EV_CURRENT {
		return ExecutableInfo{}
	}
	if ef.OSABI != elf.ELFOSABI_NONE && ef.OSABI != elf.ELFOSABI_LINUX {
		return ExecutableInfo{}
	}
	if ef.Type != elf.ET_EXEC && ef.Type != elf.ET_DYN {
		return ExecutableInfo{}
	}
	if ef.Entry == 0 {
		return ExecutableInfo{}
	}

	goarch, ok := elfGOARCH(ef.Machine, ef.Class, ef.Data)
	if !ok {
		return ExecutableInfo{}
	}

	if !validateTables(f, ef, size) {
		return ExecutableInfo{}
	}

	var entryLoad *elf.Prog
	var interpProgs []*elf.Prog
	var hasDynamic bool

	for _, p := range ef.Progs {
		switch p.Type {
		case elf.PT_LOAD:
			if p.Filesz > p.Memsz {
				return ExecutableInfo{}
			}
			if !inBounds(p.Off, p.Filesz, size) {
				return ExecutableInfo{}
			}
			if !vaddrRangeOK(ef.Class, p.Vaddr, p.Memsz) {
				return ExecutableInfo{}
			}
			if p.Flags&elf.PF_X != 0 && p.Filesz > 0 && ef.Entry >= p.Vaddr && ef.Entry-p.Vaddr < p.Filesz {
				entryLoad = p
			}
		case elf.PT_INTERP:
			if p.Filesz == 0 || p.Filesz > maxInterpLen || !inBounds(p.Off, p.Filesz, size) {
				return ExecutableInfo{}
			}
			interpProgs = append(interpProgs, p)
		case elf.PT_DYNAMIC:
			if p.Filesz > 0 && !inBounds(p.Off, p.Filesz, size) {
				return ExecutableInfo{}
			}
			hasDynamic = true
		}
	}

	if entryLoad == nil {
		return ExecutableInfo{}
	}

	if len(interpProgs) > 0 {
		if len(interpProgs) != 1 {
			return ExecutableInfo{}
		}
		interpPath, ok := readInterpreter(f, interpProgs[0])
		if !ok {
			return ExecutableInfo{}
		}
		linkage, armFloatABI := classifyInterpreter(goarch, interpPath)
		return ExecutableInfo{
			Executable:  true,
			GOARCH:      goarch,
			Linkage:     linkage,
			Interpreter: interpPath,
			ARMFloatABI: armFloatABI,
		}
	}

	// Interpreter-less ELF: only conventional ET_EXEC with verified .text and
	// no dynamic or UPX evidence qualifies as statically linked.
	if ef.Type != elf.ET_EXEC || hasDynamic {
		return ExecutableInfo{GOARCH: goarch}
	}
	if hasDynamicSection(ef) || hasUPXMarker(f, ef, size) {
		return ExecutableInfo{GOARCH: goarch}
	}
	if !hasValidStaticText(ef, entryLoad, size) {
		return ExecutableInfo{GOARCH: goarch}
	}

	return ExecutableInfo{
		Executable: true,
		GOARCH:     goarch,
		Linkage:    LinkageStatic,
	}
}

func elfGOARCH(machine elf.Machine, class elf.Class, data elf.Data) (string, bool) {
	switch {
	case machine == elf.EM_386 && class == elf.ELFCLASS32 && data == elf.ELFDATA2LSB:
		return "386", true
	case machine == elf.EM_X86_64 && class == elf.ELFCLASS64 && data == elf.ELFDATA2LSB:
		return "amd64", true
	case machine == elf.EM_ARM && class == elf.ELFCLASS32 && data == elf.ELFDATA2LSB:
		return "arm", true
	case machine == elf.EM_AARCH64 && class == elf.ELFCLASS64 && data == elf.ELFDATA2LSB:
		return "arm64", true
	case machine == elf.EM_RISCV && class == elf.ELFCLASS64 && data == elf.ELFDATA2LSB:
		return "riscv64", true
	case machine == elf.EM_LOONGARCH && class == elf.ELFCLASS64 && data == elf.ELFDATA2LSB:
		return "loong64", true
	case machine == elf.EM_S390 && class == elf.ELFCLASS64 && data == elf.ELFDATA2MSB:
		return "s390x", true
	case machine == elf.EM_PPC64 && class == elf.ELFCLASS64 && data == elf.ELFDATA2MSB:
		return "ppc64", true
	case machine == elf.EM_PPC64 && class == elf.ELFCLASS64 && data == elf.ELFDATA2LSB:
		return "ppc64le", true
	case machine == elf.EM_MIPS && class == elf.ELFCLASS32 && data == elf.ELFDATA2MSB:
		return "mips", true
	case machine == elf.EM_MIPS && class == elf.ELFCLASS32 && data == elf.ELFDATA2LSB:
		return "mipsle", true
	case machine == elf.EM_MIPS && class == elf.ELFCLASS64 && data == elf.ELFDATA2MSB:
		return "mips64", true
	case machine == elf.EM_MIPS && class == elf.ELFCLASS64 && data == elf.ELFDATA2LSB:
		return "mips64le", true
	default:
		return "", false
	}
}

func validateTables(r io.ReaderAt, ef *elf.File, size uint64) bool {
	var (
		hdrSize      uint64
		minPhentSize uint16
		minShentSize uint16
		phoff        uint64
		shoff        uint64
		phentsize    uint16
		phnum        uint16
		shentsize    uint16
		shnum        uint16
		version      uint32
	)

	switch ef.Class {
	case elf.ELFCLASS32:
		hdrSize = elf32HdrSize
		minPhentSize = elf32PhentSize
		minShentSize = elf32ShentSize
	case elf.ELFCLASS64:
		hdrSize = elf64HdrSize
		minPhentSize = elf64PhentSize
		minShentSize = elf64ShentSize
	default:
		return false
	}
	if size < hdrSize {
		return false
	}

	hdr := make([]byte, hdrSize)
	if _, err := r.ReadAt(hdr, 0); err != nil {
		return false
	}
	bo := ef.ByteOrder
	switch ef.Class {
	case elf.ELFCLASS32:
		version = bo.Uint32(hdr[20:24])
		phoff = uint64(bo.Uint32(hdr[28:32]))
		shoff = uint64(bo.Uint32(hdr[32:36]))
		phentsize = bo.Uint16(hdr[42:44])
		phnum = bo.Uint16(hdr[44:46])
		shentsize = bo.Uint16(hdr[46:48])
		shnum = bo.Uint16(hdr[48:50])
	case elf.ELFCLASS64:
		version = bo.Uint32(hdr[20:24])
		phoff = bo.Uint64(hdr[32:40])
		shoff = bo.Uint64(hdr[40:48])
		phentsize = bo.Uint16(hdr[54:56])
		phnum = bo.Uint16(hdr[56:58])
		shentsize = bo.Uint16(hdr[58:60])
		shnum = bo.Uint16(hdr[60:62])
	}
	if version != uint32(elf.EV_CURRENT) {
		return false
	}

	phCount := uint64(phnum)
	if phnum == 0xffff { // PN_XNUM
		phCount = uint64(len(ef.Progs))
	}
	if phCount == 0 || phoff == 0 || phentsize < minPhentSize || uint64(len(ef.Progs)) != phCount {
		return false
	}
	phTableSize, ok := mulUint64(uint64(phentsize), phCount)
	if !ok || !inBounds(phoff, phTableSize, size) {
		return false
	}

	shCount := uint64(shnum)
	if shnum == 0 && shoff != 0 {
		if len(ef.Sections) == 0 {
			return false
		}
		shCount = uint64(len(ef.Sections))
	}
	if shCount > 0 {
		if shoff == 0 || shentsize < minShentSize || uint64(len(ef.Sections)) != shCount {
			return false
		}
		shTableSize, ok := mulUint64(uint64(shentsize), shCount)
		if !ok || !inBounds(shoff, shTableSize, size) {
			return false
		}
	}

	for _, sec := range ef.Sections {
		if sec.Type == elf.SHT_NULL || sec.Type == elf.SHT_NOBITS || sec.FileSize == 0 {
			continue
		}
		if !inBounds(sec.Offset, sec.FileSize, size) {
			return false
		}
	}
	return true
}

func readInterpreter(r io.ReaderAt, p *elf.Prog) (string, bool) {
	buf := make([]byte, p.Filesz)
	if _, err := r.ReadAt(buf, int64(p.Off)); err != nil {
		return "", false
	}
	if len(buf) < 2 || buf[len(buf)-1] != 0 {
		return "", false
	}
	raw := buf[:len(buf)-1]
	if bytes.IndexByte(raw, 0) >= 0 {
		return "", false
	}
	interp := string(raw)
	if !strings.HasPrefix(interp, "/") || strings.Contains(interp, `\`) {
		return "", false
	}
	if path.Clean(interp) != interp {
		return "", false
	}
	for i := range len(interp) {
		if interp[i] < 0x20 || interp[i] == 0x7f {
			return "", false
		}
	}
	return interp, true
}

func classifyInterpreter(goarch, interp string) (Linkage, string) {
	dir, base := path.Split(interp)
	dir = strings.TrimSuffix(dir, "/")

	if abi, ok := matchMuslInterpreter(goarch, dir, base); ok {
		return LinkageDynamicMusl, abi
	}
	if abi, ok := matchGNUInterpreter(goarch, dir, base); ok {
		return LinkageDynamicGNU, abi
	}
	return LinkageDynamicUnsupported, ""
}

func matchMuslInterpreter(goarch, dir, base string) (string, bool) {
	if dir != "/lib" && dir != "/lib64" {
		return "", false
	}
	switch goarch {
	case "386":
		return "", base == "ld-musl-i386.so.1"
	case "amd64":
		return "", base == "ld-musl-x86_64.so.1"
	case "arm":
		switch base {
		case "ld-musl-arm.so.1":
			return "softfloat", true
		case "ld-musl-armhf.so.1":
			return "hardfloat", true
		}
	case "arm64":
		return "", base == "ld-musl-aarch64.so.1"
	case "riscv64":
		return "", base == "ld-musl-riscv64.so.1"
	case "loong64":
		return "", base == "ld-musl-loongarch64.so.1"
	case "s390x":
		return "", base == "ld-musl-s390x.so.1"
	case "ppc64":
		return "", base == "ld-musl-powerpc64.so.1"
	case "ppc64le":
		return "", base == "ld-musl-powerpc64le.so.1"
	case "mips":
		return "", base == "ld-musl-mips.so.1"
	case "mipsle":
		return "", base == "ld-musl-mipsel.so.1"
	case "mips64":
		return "", base == "ld-musl-mips64.so.1"
	case "mips64le":
		return "", base == "ld-musl-mips64el.so.1"
	}
	return "", false
}

func matchGNUInterpreter(goarch, dir, base string) (string, bool) {
	switch goarch {
	case "386":
		if base == "ld-linux.so.2" && isGNUDir(dir, "i386-linux-gnu", true, false, true) {
			return "", true
		}
	case "amd64":
		if base == "ld-linux-x86-64.so.2" && isGNUDir(dir, "x86_64-linux-gnu", true, true, false) {
			return "", true
		}
	case "arm":
		if base == "ld-linux.so.3" && isGNUDir(dir, "arm-linux-gnueabi", true, false, false) {
			return "softfloat", true
		}
		if base == "ld-linux-armhf.so.3" && isGNUDir(dir, "arm-linux-gnueabihf", true, false, false) {
			return "hardfloat", true
		}
	case "arm64":
		if base == "ld-linux-aarch64.so.1" && isGNUDir(dir, "aarch64-linux-gnu", true, true, false) {
			return "", true
		}
	case "riscv64":
		if base == "ld-linux-riscv64-lp64d.so.1" && isGNUDir(dir, "riscv64-linux-gnu", true, true, false) {
			return "", true
		}
	case "loong64":
		if base == "ld-linux-loongarch-lp64d.so.1" && isGNUDir(dir, "loongarch64-linux-gnu", true, true, false) {
			return "", true
		}
	case "s390x":
		if base == "ld64.so.1" && isGNUDir(dir, "s390x-linux-gnu", true, true, false) {
			return "", true
		}
	case "ppc64":
		if base == "ld64.so.1" && isGNUDir(dir, "powerpc64-linux-gnu", true, true, false) {
			return "", true
		}
	case "ppc64le":
		if base == "ld64.so.2" && isGNUDir(dir, "powerpc64le-linux-gnu", true, true, false) {
			return "", true
		}
	case "mips":
		if base == "ld.so.1" && isGNUDir(dir, "mips-linux-gnu", true, false, false) {
			return "", true
		}
	case "mipsle":
		if base == "ld.so.1" && isGNUDir(dir, "mipsel-linux-gnu", true, false, false) {
			return "", true
		}
	case "mips64":
		if base == "ld.so.1" && isGNUDir(dir, "mips64-linux-gnuabi64", false, true, false) {
			return "", true
		}
	case "mips64le":
		if base == "ld.so.1" && isGNUDir(dir, "mips64el-linux-gnuabi64", false, true, false) {
			return "", true
		}
	}
	return "", false
}

func isGNUDir(dir, triplet string, allowLib, allowLib64, allowLib32 bool) bool {
	if allowLib && dir == "/lib" {
		return true
	}
	if allowLib64 && dir == "/lib64" {
		return true
	}
	if allowLib32 && dir == "/lib32" {
		return true
	}
	return dir == path.Join("/lib", triplet) || dir == path.Join("/usr/lib", triplet)
}

func hasDynamicSection(ef *elf.File) bool {
	for _, sec := range ef.Sections {
		switch sec.Type {
		case elf.SHT_DYNAMIC, elf.SHT_DYNSYM:
			return true
		}
		switch sec.Name {
		case ".interp", ".dynamic", ".dynsym":
			return true
		}
	}
	return false
}

func hasUPXMarker(r io.ReaderAt, ef *elf.File, size uint64) bool {
	for _, sec := range ef.Sections {
		if sec.Name == "UPX0" || sec.Name == "UPX1" {
			return true
		}
	}
	headLen := min(size, upxScanWindow)
	head := make([]byte, headLen)
	if _, err := r.ReadAt(head, 0); err != nil {
		return true
	}
	if bytes.Contains(head, []byte("UPX!")) {
		return true
	}
	if size > upxScanWindow {
		tailOff := int64(size - upxScanWindow)
		tail := make([]byte, upxScanWindow)
		if _, err := r.ReadAt(tail, tailOff); err != nil {
			return true
		}
		if bytes.Contains(tail, []byte("UPX!")) {
			return true
		}
	}
	return false
}

func hasValidStaticText(ef *elf.File, entryLoad *elf.Prog, size uint64) bool {
	const wantFlags = elf.SHF_ALLOC | elf.SHF_EXECINSTR
	for _, sec := range ef.Sections {
		if sec.Name != ".text" || sec.Type != elf.SHT_PROGBITS || sec.Size == 0 {
			continue
		}
		if sec.Flags&wantFlags != wantFlags {
			continue
		}
		if !inBounds(sec.Offset, sec.Size, size) {
			continue
		}
		if ef.Entry < sec.Addr || ef.Entry-sec.Addr >= sec.Size {
			continue
		}
		if sec.Addr < entryLoad.Vaddr || sec.Addr-entryLoad.Vaddr > entryLoad.Filesz {
			continue
		}
		if sec.Size > entryLoad.Filesz-(sec.Addr-entryLoad.Vaddr) {
			continue
		}
		if sec.Offset < entryLoad.Off || sec.Offset-entryLoad.Off != sec.Addr-entryLoad.Vaddr {
			continue
		}
		return true
	}
	return false
}

func inBounds(off, length, size uint64) bool {
	return off <= size && length <= size-off
}

func mulUint64(a, b uint64) (uint64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	if a > math.MaxUint64/b {
		return 0, false
	}
	return a * b, true
}

func vaddrRangeOK(class elf.Class, vaddr, memsz uint64) bool {
	if class == elf.ELFCLASS32 {
		return vaddr <= math.MaxUint32 && memsz <= math.MaxUint32-vaddr
	}
	return memsz <= math.MaxUint64-vaddr
}
