// Linux 生产环境检查服务所在文件系统。数据库或 RouterAPI 使用独立挂载时还需配合主机监测。
package station

import "syscall"

// lowDisk 取普通用户实际可用块数，预留的管理员专用空间不计入可用容量。
func lowDisk() bool {
	var info syscall.Statfs_t
	return syscall.Statfs("/", &info) == nil && info.Bavail < info.Blocks/10
}
