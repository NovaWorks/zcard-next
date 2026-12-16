package admincmd

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/authz"
)

func runRoleAudit(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("admin audit-roles", flag.ContinueOnError)
	confDir := fs.String("conf", "configs", "配置目录")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("audit-roles 只接受 --conf 参数")
	}

	return withExistingDB(*confDir, func(d *data.Data, _, _, _ string) error {
		roles, err := authz.NewRoleRepoImpl(d).Roles(context.Background())
		if err != nil {
			return fmt.Errorf("读取角色权限失败，请确认数据库和表结构")
		}
		dir := authz.BuildDirectory()
		var denied, pending int
		for _, role := range roles {
			blocked, review := dir.ReviewRole(role)
			denied += len(blocked)
			pending += len(review)
			if len(blocked) > 0 {
				fmt.Fprintf(out, "角色 %d %q 已拦截 %s\n", role.ID, role.Code, strings.Join(blocked, ", "))
			}
			if len(review) > 0 {
				fmt.Fprintf(out, "角色 %d %q 建议复核 %s\n", role.ID, role.Code, strings.Join(review, ", "))
			}
		}
		_, err = fmt.Fprintf(out, "只读检查完成，共 %d 个角色，已拦截 %d 项，建议复核 %d 项，未修改授权。\n", len(roles), denied, pending)
		return err
	})
}
