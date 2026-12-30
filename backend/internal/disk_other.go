//go:build !linux

// 非 Linux 开发机不提供宿主机磁盘告警，资金核对与邮件逻辑照常执行。
package station

func lowDisk() bool { return false }
