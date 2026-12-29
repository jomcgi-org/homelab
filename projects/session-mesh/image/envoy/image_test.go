package image

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/elf"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const modulePath = "usr/lib/envoy/libmesh_envoy.so"

type descriptor struct {
	Digest string `json:"digest"`
}

func blob(t *testing.T, layout, digest string) string {
	t.Helper()
	return filepath.Join(layout, "blobs", strings.Replace(digest, ":", "/", 1))
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, v)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Unpacks one layer. The root of the test directory confines each path.
func unpack(t *testing.T, path string, root *os.Root) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var layer io.Reader = file
	if zipped, err := gzip.NewReader(file); err == nil {
		layer = zipped
	} else if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	for entries := tar.NewReader(layer); ; {
		entry, err := entries.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Clean(strings.TrimPrefix(entry.Name, "/"))
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		switch entry.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeSymlink:
			if err = root.Symlink(entry.Linkname, name); errors.Is(err, fs.ErrExist) {
				err = nil
			}
		case tar.TypeReg:
			var out *os.File
			if out, err = root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755); err == nil {
				_, err = io.Copy(out, entries)
				err = errors.Join(err, out.Close())
			}
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// Runs the Envoy of the image with the loader and the libraries of the image, so
// a library that only a build machine has fails here and not in a pod.
func TestEnvoyLoadsTheModuleWithTheLibrariesOfTheImage(t *testing.T) {
	layout := os.Getenv("IMAGE_LAYOUT")
	var index struct{ Manifests []descriptor }
	readJSON(t, filepath.Join(layout, "index.json"), &index)
	if len(index.Manifests) != 1 {
		t.Fatalf("%d manifests, want 1", len(index.Manifests))
	}
	var manifest struct {
		Config descriptor
		Layers []descriptor
	}
	readJSON(t, blob(t, layout, index.Manifests[0].Digest), &manifest)
	var config struct {
		Architecture, OS string
		Config           struct{ Env, Entrypoint, Cmd []string }
	}
	readJSON(t, blob(t, layout, manifest.Config.Digest), &config)
	search := "ENVOY_DYNAMIC_MODULES_SEARCH_PATH=/" + filepath.Dir(modulePath)
	if config.Architecture != "amd64" || config.OS != "linux" || !slices.Contains(config.Config.Env, search) {
		t.Errorf("config: %+v", config)
	}
	if entry := config.Config.Entrypoint; len(entry) != 1 || filepath.Base(entry[0]) != "envoy" {
		t.Fatalf("entry point %q", entry)
	}

	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, layer := range manifest.Layers {
		unpack(t, blob(t, layout, layer.Digest), root)
	}
	if info, err := root.Stat(modulePath); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s: %v", modulePath, err)
	}

	// ld.so --library-path still falls back to host /lib and /usr/lib, so verify
	// every DT_NEEDED library of Envoy and the module exists inside the image.
	libDirs := []string{
		filepath.Join(dir, "lib/x86_64-linux-gnu"),
		filepath.Join(dir, "usr/lib/x86_64-linux-gnu"),
		filepath.Join(dir, "lib64"),
		filepath.Join(dir, "usr/lib64"),
	}
	for _, bin := range []string{config.Config.Entrypoint[0], modulePath} {
		f, err := elf.Open(filepath.Join(dir, bin))
		if err != nil {
			t.Fatalf("elf.Open(%s): %v", bin, err)
		}
		needed, err := f.ImportedLibraries()
		f.Close()
		if err != nil {
			t.Fatalf("ImportedLibraries(%s): %v", bin, err)
		}
		for _, lib := range needed {
			found := false
			for _, libDir := range libDirs {
				if _, err := os.Stat(filepath.Join(libDir, lib)); err == nil {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s needs %s, which is absent from the distroless image (all NEEDED: %v)", bin, lib, needed)
			}
		}
	}

	envoy := func(args ...string) ([]byte, error) {
		libraries := []string{filepath.Join(dir, "lib/x86_64-linux-gnu"), filepath.Join(dir, "usr/lib/x86_64-linux-gnu")}
		loader := []string{"--inhibit-cache", "--library-path", strings.Join(libraries, ":"), filepath.Join(dir, config.Config.Entrypoint[0])}
		cmd := exec.Command(filepath.Join(dir, "lib64/ld-linux-x86-64.so.2"), append(loader, args...)...)
		cmd.Env = []string{"ENVOY_DYNAMIC_MODULES_SEARCH_PATH=" + filepath.Join(dir, filepath.Dir(modulePath))}
		return cmd.CombinedOutput()
	}
	if out, err := envoy("--version"); err != nil || !bytes.Contains(out, []byte("/1.40.2/")) {
		t.Fatalf("envoy --version: %v\n%s", err, out)
	}
	validate := func(module string) ([]byte, error) {
		return envoy("--mode", "validate", "--config-yaml", strings.ReplaceAll(bootstrap, "MODULE", module))
	}
	if out, err := validate("mesh_envoy"); err != nil {
		t.Errorf("Envoy refuses the module: %v\n%s", err, out)
	}
	// Without this, a validation that loads nothing would pass too.
	if out, err := validate("no_such_module"); err == nil {
		t.Errorf("Envoy accepts a module that does not exist:\n%s", out)
	}
}

const bootstrap = `
bootstrap_extensions:
  - name: envoy.bootstrap.dynamic_modules
    typed_config:
      "@type": type.googleapis.com/envoy.extensions.bootstrap.dynamic_modules.v3.DynamicModuleBootstrapExtension
      dynamic_module_config: {name: MODULE, do_not_close: true}
      extension_name: mesh_control
      extension_config:
        "@type": type.googleapis.com/google.protobuf.Struct
        value: {control_socket: /run/mesh-envoy/control.sock}
static_resources: {}
`
