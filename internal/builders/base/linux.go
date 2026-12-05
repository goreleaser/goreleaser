package base

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/elf"
)

// RecordLinuxExecutable records verified native ELF runtime evidence on a
// Linux Binary artifact immediately after its builder finishes writing it.
func RecordLinuxExecutable(a *artifact.Artifact) {
	if a == nil || a.Type != artifact.Binary || a.Goos != "linux" {
		return
	}
	a.LinuxExecutable = &artifact.LinuxExecutable{
		Producer: InspectLinuxRuntime(a.Path),
	}
}

// InspectLinuxRuntime inspects a file on disk and maps the ELF executable
// inspection result into an artifact.LinuxRuntime value.
func InspectLinuxRuntime(filePath string) artifact.LinuxRuntime {
	info := elf.InspectExecutable(filePath)
	return artifact.LinuxRuntime{
		Executable:  info.Executable,
		GOARCH:      info.GOARCH,
		Linkage:     mapLinkage(info.Linkage),
		Interpreter: info.Interpreter,
		ARMFloatABI: info.ARMFloatABI,
	}
}

// FileSHA256 computes the lowercase hex SHA-256 digest of a regular file
// without mutating artifact extras.
func FileSHA256(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func mapLinkage(l elf.Linkage) artifact.LinuxLinkage {
	switch l {
	case elf.LinkageStatic:
		return artifact.LinuxLinkageStatic
	case elf.LinkageDynamicGNU:
		return artifact.LinuxLinkageDynamicGNU
	case elf.LinkageDynamicMusl:
		return artifact.LinuxLinkageDynamicMusl
	case elf.LinkageDynamicUnsupported:
		return artifact.LinuxLinkageDynamicUnsupported
	default:
		return artifact.LinuxLinkageUnknown
	}
}
