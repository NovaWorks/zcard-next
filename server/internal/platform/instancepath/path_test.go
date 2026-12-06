package instancepath

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T) (caller, base, binary string) {
	t.Helper()
	caller, base = t.TempDir(), t.TempDir()
	caller, _ = filepath.EvalSymlinks(caller)
	base, _ = filepath.EvalSymlinks(base)
	t.Chdir(caller)
	binary = filepath.Join(base, "zcard")
	if err := os.WriteFile(binary, []byte("fixture"), 0755); err != nil {
		t.Fatal(err)
	}
	return
}

func TestImplicitInstanceUsesRealExecutableAndPreservesOperatorFiles(t *testing.T) {
	caller, base, binary := fixture(t)
	link := filepath.Join(t.TempDir(), "zcard-link")
	if err := os.Symlink(binary, link); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	conf := fs.String("conf", "configs", "")
	input := fs.String("archive", "", "")
	abs := fs.String("descriptor", "", "")
	password := fs.String("password", "", "")
	dsn := fs.String("dsn-old", "", "")
	if err := fs.Parse([]string{"--archive", "packages/signed.zip", "--descriptor", filepath.Join(caller, "descriptor.json"), "--password", "-conf", "--dsn-old", "user:secret@tcp(host:3306)/db"}); err != nil {
		t.Fatal(err)
	}
	if err := apply(fs, conf, func() (string, error) { return link, nil }, input, abs); err != nil {
		t.Fatal(err)
	}
	cwd, _ := os.Getwd()
	if cwd != base || *conf != filepath.Join(base, "configs") || *input != filepath.Join(caller, "packages/signed.zip") || *abs != filepath.Join(caller, "descriptor.json") {
		t.Fatal("default instance or explicit file path changed incorrectly")
	}
	if *password != "-conf" || *dsn != "user:secret@tcp(host:3306)/db" {
		t.Fatal("non-path flag rewritten or mistaken for configuration flag")
	}
	if err := os.MkdirAll("data/uploads", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "data/uploads")); err != nil {
		t.Fatal("default data is not anchored beside the executable")
	}
	if _, err := os.Stat(filepath.Join(caller, "data")); !os.IsNotExist(err) {
		t.Fatal("default data leaked into the invoking directory")
	}
}

func TestExplicitConfigurationKeepsCallerSemantics(t *testing.T) {
	for _, args := range [][]string{{"-conf", "configs"}, {"--conf", "./chosen"}, {"-conf=relative"}, {"--conf=/absolute/configs"}, {"--conf="}} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			caller, _, _ := fixture(t)
			fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
			conf := fs.String("conf", "configs", "")
			path := "local.zip"
			if err := fs.Parse(args); err != nil {
				t.Fatal(err)
			}
			original := *conf
			if err := apply(fs, conf, func() (string, error) { return "", errors.New("must not inspect executable") }, &path); err != nil {
				t.Fatal(err)
			}
			cwd, _ := os.Getwd()
			if cwd != caller || *conf != original || path != "local.zip" {
				t.Fatal("explicit configuration changed cwd or path arguments")
			}
		})
	}
}

func TestImplicitInstanceRefusesExistingCallerConfig(t *testing.T) {
	for _, dangling := range []bool{false, true} {
		t.Run(map[bool]string{false: "file", true: "dangling_symlink"}[dangling], func(t *testing.T) {
			caller, base, binary := fixture(t)
			if err := os.Mkdir(filepath.Join(caller, "configs"), 0700); err != nil {
				t.Fatal(err)
			}
			old := filepath.Join(caller, "configs/config.yaml")
			var err error
			if dangling {
				err = os.Symlink(filepath.Join(caller, "missing-old-config"), old)
			} else {
				err = os.WriteFile(old, []byte("existing keys"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
			conf := fs.String("conf", "configs", "")
			fs.Parse(nil)
			input := "file.json"
			if err := apply(fs, conf, func() (string, error) { return binary, nil }, &input); err == nil || !strings.Contains(err.Error(), "-conf") {
				t.Fatalf("old instance silently replaced: %v", err)
			}
			cwd, _ := os.Getwd()
			if cwd != caller || *conf != "configs" || input != "file.json" {
				t.Fatal("failed default resolution changed process state")
			}
			if _, err := os.Stat(filepath.Join(base, "configs")); !os.IsNotExist(err) {
				t.Fatal("guard created a fresh instance")
			}
		})
	}
}

func TestExecutableFailureDoesNotChangeContext(t *testing.T) {
	caller, _, _ := fixture(t)
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	conf := fs.String("conf", "configs", "")
	fs.Parse(nil)
	input := "input.json"
	if err := apply(fs, conf, func() (string, error) { return "", errors.New("unavailable") }, &input); err == nil {
		t.Fatal("executable lookup failure ignored")
	}
	cwd, _ := os.Getwd()
	if cwd != caller || *conf != "configs" || input != "input.json" {
		t.Fatal("failed lookup changed caller paths")
	}
}

func TestOperatorInputPreservesSymlinkParentResolution(t *testing.T) {
	caller, _, binary := fixture(t)
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "nested"), filepath.Join(caller, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(caller, "file.json"), []byte("wrong lexical file"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "file.json"), []byte("intended kernel file"), 0600); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	conf := fs.String("conf", "configs", "")
	input := fs.String("archive", "", "")
	if err := fs.Parse([]string{"--archive", "link/../file.json"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(*input)
	if err != nil || string(before) != "intended kernel file" {
		t.Fatalf("invalid symlink fixture: %v", err)
	}
	if err := apply(fs, conf, func() (string, error) { return binary, nil }, input); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(*input)
	if err != nil || string(after) != string(before) {
		t.Fatalf("operator file changed after instance cwd resolution: %v", err)
	}
}
