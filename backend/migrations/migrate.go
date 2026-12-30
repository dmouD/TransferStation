// Package migrations 将按文件名排序的 SQL 随服务发布，避免运行目录影响空库初始化。
package migrations

import (
	"context"
	"embed"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed *.sql
var files embed.FS

// Run 在同一个事务中串行应用未执行过的迁移。实例同时启动时，后到者等待前一个提交后重新检查版本。
func Run(ctx context.Context, p *pgxpool.Pool) error {
	return pgx.BeginFunc(ctx, p, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(710823); CREATE TABLE IF NOT EXISTS schema_migrations(version text PRIMARY KEY)"); err != nil {
			return err
		}
		list, err := files.ReadDir(".")
		if err != nil {
			return err
		}
		for _, f := range list {
			var exists bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM schema_migrations WHERE version=$1)", f.Name()).Scan(&exists); err != nil {
				return err
			}
			if exists {
				continue
			}
			sql, err := files.ReadFile(f.Name())
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("%s: %w", f.Name(), err)
			}
			if _, err = tx.Exec(ctx, "INSERT INTO schema_migrations VALUES($1)", f.Name()); err != nil {
				return err
			}
		}
		return nil
	})
}
