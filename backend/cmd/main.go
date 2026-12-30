// Command station 在回环地址提供 API。admin 子命令单独初始化管理员，无公网抢注入口。
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	station "transferstation/internal"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := station.Open(ctx)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	if len(os.Args) > 1 {
		if os.Args[1] != "admin" {
			log.Fatal("仅支持 admin 命令")
		}
		if err = s.Bootstrap(ctx, os.Getenv("ADMIN_EMAIL"), os.Getenv("ADMIN_PASSWORD")); err != nil {
			log.Fatal(err)
		}
		log.Println("管理员创建成功")
		return
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8210"
	}
	srv := &http.Server{Addr: "127.0.0.1:" + port, Handler: s.API(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: 390 * time.Second, IdleTimeout: 90 * time.Second}
	done := make(chan struct{})
	go func() { defer close(done); s.Jobs(ctx) }()
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	log.Println("监听", srv.Addr)
	<-ctx.Done()
	// 给长推理留足排空时间，强制退出留下的冻结由下次启动的恢复任务核查。
	drain, cancel := context.WithTimeout(context.Background(), 340*time.Second)
	defer cancel()
	if err := srv.Shutdown(drain); err != nil {
		log.Println("等待请求结束超时")
	}
	<-done
}
