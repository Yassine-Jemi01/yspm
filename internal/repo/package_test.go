package repo

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Yassine-Jemi01/yspm/internal/model"
)

func TestYSPKGBuildReadAndExtract(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr", "bin"), 0o755); err != nil { t.Fatal(err) }
	src := filepath.Join(root, "usr", "bin", "hello")
	if err := os.WriteFile(src, []byte("#!/bin/sh\necho hello\n"), 0o755); err != nil { t.Fatal(err) }
	if err := os.WriteFile(filepath.Join(root, "etc.conf"), []byte("initial\n"), 0o644); err != nil { t.Fatal(err) }

	p := model.Package{
		Name:         "hello",
		Version:      "1.0.0",
		Description:  "test package",
		OS:           "linux",
		Architecture: "x86_64",
		License:      "GPL-3.0",
		ABI:          "yspm-abi-1",
		Format:       PackageFormat,
	}
	out := filepath.Join(t.TempDir(), "hello.yspkg")
	if err := BuildPackage(root, out, p, ""); err != nil { t.Fatal(err) }

	got, err := ReadPackageMetadata(out)
	if err != nil { t.Fatal(err) }
	if got.Name != "hello" || got.Version != "1.0.0" || got.Format != PackageFormat { t.Fatalf("unexpected metadata: %+v", got) }

	files, err := ListPackageFiles(out)
	if err != nil { t.Fatal(err) }
	found := false
	for _, f := range files {
		if f.Path == "usr/bin/hello" && f.Type == "file" { found = true }
	}
	if !found { t.Fatalf("hello file missing from manifest: %+v", files) }

	dest := filepath.Join(t.TempDir(), "extract")
	if err := ExtractPackage(out, dest); err != nil { t.Fatal(err) }
	b, err := os.ReadFile(filepath.Join(dest, "usr", "bin", "hello"))
	if err != nil { t.Fatal(err) }
	if string(b) != "#!/bin/sh\necho hello\n" { t.Fatalf("unexpected extracted content: %q", b) }
}


func TestReadPackageMetadataRejectsCorruptGzipTrailer(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "payload"), []byte("package payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := model.Package{
		Name: "metadata-check", Version: "1.0.0", OS: "linux",
		Architecture: "x86_64", ABI: "yspm-abi-1",
		Format: PackageFormat, License: "GPL-3.0",
	}
	archive := filepath.Join(t.TempDir(), "metadata-check.yspkg")
	if err := BuildPackage(root, archive, pkg, ""); err != nil {
		t.Fatalf("build package: %v", err)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 8 {
		t.Fatal("package archive is too short to contain a gzip trailer")
	}
	// Corrupt the gzip CRC32 while leaving the tar metadata header readable.
	data[len(data)-8] ^= 0xff
	if err := os.WriteFile(archive, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPackageMetadata(archive); err == nil {
		t.Fatal("expected metadata reader to reject a corrupt gzip trailer")
	}
	if _, err := ReadPackageData(archive); err == nil {
		t.Fatal("expected package data reader to reject a corrupt gzip trailer")
	}
	if _, err := ListPackageFiles(archive); err == nil {
		t.Fatal("expected package file-list reader to reject a corrupt gzip trailer")
	}
}


func TestBuildPackageRejectsSymlinkEscapingPackageRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink("../../outside", filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	output := filepath.Join(t.TempDir(), "unsafe.yspkg")
	pkg := model.Package{
		Name: "unsafe-symlink", Version: "1.0.0", OS: "linux",
		Architecture: "x86_64", ABI: "yspm-abi-1",
		Format: PackageFormat, License: "GPL-3.0",
	}
	if err := BuildPackage(root, output, pkg, ""); err == nil {
		t.Fatal("expected package builder to reject a symlink escaping its root")
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("unsafe package archive should not be created: %v", err)
	}
}
