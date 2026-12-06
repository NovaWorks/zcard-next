package data

import (
	"path/filepath"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
)

// 终审 I5：配置里没写 max_open_conns 时连接池有保守的缺省上限（与 config.example.yaml、安装模板一致）；写了就照用。
func TestNewDataDefaultMaxOpenConns(t *testing.T) {
	for name, tc := range map[string]struct {
		set  int32
		want int
	}{"未配置": {0, DefaultMaxOpenConns}, "显式配置": {7, 7}} {
		t.Run(name, func(t *testing.T) {
			d, cleanup, err := NewData(&conf.Data{Database: &conf.Data_Database{Driver: "sqlite",
				Source: "file:" + filepath.Join(t.TempDir(), "pool.db"), MaxOpenConns: tc.set}})
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			if got := d.DB.Stats().MaxOpenConnections; got != tc.want {
				t.Fatalf("MaxOpenConnections = %d, want %d", got, tc.want)
			}
		})
	}
	if DefaultMaxOpenConns != 20 {
		t.Fatal("缺省上限应与 config.example.yaml、安装模板的 20 一致")
	}
}
