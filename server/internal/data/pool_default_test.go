package data

import (
	"context"
	"database/sql"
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
			// 空闲连接缺省 5（Go 缺省 2 会让高并发下连接反复重建）：借出 8 个再还回，留下的空闲连接数即上限。
			var conns []*sql.Conn
			for i := 0; i < min(8, tc.want); i++ {
				c, err := d.DB.Conn(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				conns = append(conns, c)
			}
			for _, c := range conns {
				_ = c.Close()
			}
			if idle, want := d.DB.Stats().Idle, min(DefaultMaxIdleConns, tc.want); idle != want {
				t.Fatalf("空闲连接 = %d, want %d", idle, want)
			}
		})
	}
	if DefaultMaxOpenConns != 20 {
		t.Fatal("缺省上限应与 config.example.yaml、安装模板的 20 一致")
	}
}
