// plugin-pack signs an offline first-party plugin artifact (v1, v2 or v3 manifest; --ui only for v3). No keys are generated or embedded.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

type entry struct {
	name string
	raw  []byte
}

// collectUI 读取 --ui 目录，按路径排序返回 ui/** 条目；只收普通文件，路径、扩展名与上限按契约校验。
func collectUI(dir string) ([]entry, error) {
	var out []entry
	total := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("ui: not a regular file: %s", p)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		name := "ui/" + filepath.ToSlash(rel)
		if !pc.UIFileAllowed(name) {
			return fmt.Errorf("ui: path or extension not allowed: %s", name)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		total += len(raw)
		if len(out) >= pc.MaxUIFiles || total > pc.MaxUIBytes {
			return fmt.Errorf("ui: more than %d files or %d bytes", pc.MaxUIFiles, pc.MaxUIBytes)
		}
		out = append(out, entry{name, raw})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, err
}

func run(args []string) error {
	fl := flag.NewFlagSet("plugin-pack", flag.ContinueOnError)
	manifest := fl.String("manifest", "", "manifest.json")
	script := fl.String("script", "", "main.js")
	uiDir := fl.String("ui", "", "optional ui/ directory (manifest v3 only)")
	keyPath := fl.String("key", "", "Ed25519 PKCS8 PEM private key, mode 0600")
	keyID := fl.String("key-id", "", "approved key ID")
	out := fl.String("out", "", "new output directory")
	if err := fl.Parse(args); err != nil {
		return err
	}
	mraw, err := os.ReadFile(*manifest)
	if err != nil {
		return err
	}
	if err = pc.Validate(pc.ManifestKind, mraw); err != nil {
		return err
	}
	var m pc.Manifest
	if err = json.Unmarshal(mraw, &m); err != nil {
		return err
	}
	js, err := os.ReadFile(*script)
	if err != nil {
		return err
	}
	if len(js) > pc.MaxScriptBytes {
		return fmt.Errorf("script too large")
	}
	entries := []entry{{"manifest.json", mraw}, {"main.js", js}}
	if *uiDir != "" {
		if m.SchemaVersion < pc.SchemaVersionV3 {
			return fmt.Errorf("--ui requires manifest v3")
		}
		ui, err := collectUI(*uiDir)
		if err != nil {
			return err
		}
		entries = append(entries, ui...)
	}
	st, err := os.Stat(*keyPath)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("private key must be a private regular file")
	}
	kb, err := os.ReadFile(*keyPath)
	if err != nil {
		return err
	}
	block, _ := pem.Decode(kb)
	if block == nil {
		return fmt.Errorf("invalid PEM")
	}
	pk, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return err
	}
	key, ok := pk.(ed25519.PrivateKey)
	if !ok {
		return fmt.Errorf("Ed25519 key required")
	}
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, f := range entries {
		w, e := zw.Create(f.name)
		if e != nil {
			return e
		}
		if _, e = w.Write(f.raw); e != nil {
			return e
		}
	}
	if err = zw.Close(); err != nil {
		return err
	}
	d := pc.ArtifactDescriptor{SchemaVersion: 1, PluginID: m.ID, Version: m.Version, ManifestSHA256: sum(mraw), ArchiveSHA256: sum(b.Bytes()), ArchiveBytes: pc.Decimal(strconv.Itoa(b.Len())), KeyID: *keyID}
	message, err := pc.SigningMessage(d)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(d)
	if *out == "" {
		return fmt.Errorf("--out required")
	}
	if err = os.Mkdir(*out, 0700); err != nil {
		return err
	}
	for name, content := range map[string][]byte{"descriptor.json": raw, "signature.ed25519": ed25519.Sign(key, message), "plugin.zplug": b.Bytes()} {
		if err = os.WriteFile(filepath.Join(*out, name), content, 0600); err != nil {
			return err
		}
	}
	fmt.Println(d.ArchiveSHA256)
	return nil
}
