// Package instancepath anchors an implicit instance to the real executable while
// preserving explicit configuration and operator-supplied file paths.
package instancepath

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

// Apply must run after parsing flags and before opening any configuration or
// input file. An explicit -conf keeps all existing caller-relative behavior.
// Otherwise only the supplied file path flags are made absolute before cwd is
// changed, so passwords, DSNs and other string arguments remain untouched.
func Apply(fs *flag.FlagSet, confDir *string, inputPaths ...*string) error {
	return apply(fs, confDir, os.Executable, inputPaths...)
}

func apply(fs *flag.FlagSet, confDir *string, executable func() (string, error), inputPaths ...*string) error {
	if fs == nil || confDir == nil || !fs.Parsed() {
		return fmt.Errorf("instancepath: 配置参数尚未解析")
	}
	explicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "conf" {
			explicit = true
		}
	})
	if explicit {
		return nil
	}
	original, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("instancepath: 无法读取当前目录: %w", err)
	}
	bin, err := executable()
	if err != nil {
		return fmt.Errorf("instancepath: 无法定位程序，请显式指定 -conf: %w", err)
	}
	real, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return fmt.Errorf("instancepath: 无法解析程序真实路径，请显式指定 -conf: %w", err)
	}
	real, err = filepath.Abs(real)
	if err != nil {
		return fmt.Errorf("instancepath: 无法解析程序目录: %w", err)
	}
	base := filepath.Dir(real)
	config := filepath.Join(base, "configs")
	if _, err := os.Lstat(filepath.Join(config, "config.yaml")); os.IsNotExist(err) {
		oldConfig := filepath.Join(original, "configs", "config.yaml")
		if _, oldErr := os.Lstat(oldConfig); oldErr == nil {
			return fmt.Errorf("程序目录尚无配置，但原工作目录已有配置；请从原工作目录使用 -conf %s 显式选择旧实例，不会自动迁移配置、密钥或数据库", filepath.Dir(oldConfig))
		} else if !os.IsNotExist(oldErr) {
			return fmt.Errorf("instancepath: 无法检查原实例配置: %w", oldErr)
		}
	} else if err != nil {
		return fmt.Errorf("instancepath: 无法检查程序目录配置: %w", err)
	}
	resolved := make([]string, len(inputPaths))
	for i, path := range inputPaths {
		if path == nil || *path == "" || filepath.IsAbs(*path) {
			continue
		}
		// Preserve kernel resolution of symlink/.. instead of lexically cleaning
		// it into a different operator file. Outputs need not exist yet.
		resolved[i] = original + string(os.PathSeparator) + *path
	}
	if err := os.Chdir(base); err != nil {
		return fmt.Errorf("instancepath: 无法进入程序目录 %s: %w", base, err)
	}
	*confDir = config
	for i, path := range inputPaths {
		if resolved[i] != "" {
			*path = resolved[i]
		}
	}
	return nil
}
