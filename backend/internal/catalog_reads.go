// 正式模型目录和推理前的目录核对可以共享同一笔在途 GET。这里从不缓存已完成的
// 目录，也不合并推理 POST、免费预览或运营单线检测。授权和报价判断仍由每个请求完成。
package station

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"transferstation/internal/wire"
)

// catalogReads 属于单个 Server 实例。锁只保护读任务的登记、退出和移除，不能持锁访问网络。
type catalogReads struct {
	mu      sync.Mutex
	pending map[catalogReadKey]*catalogRead
}

// catalogReadKey 按商家、线路修订与凭据代次隔离。旧兼容池没有线路编号和代次，
// 额外比对源、虚拟主机和服务端密钥摘要。短探测和长探测的超时语义也必须独立。
type catalogReadKey struct {
	provider, route, origin, host, credential string
	revision, generation                      int
	protocol                                  wire.Protocol
	window                                    time.Duration
}

// catalogRead 在 ready 关闭后发布只读的供应商原始型号。调用方只在自己的授权集合
// 上读取或过滤，不在此处保存任何客户资料、会话、型号权限或最终分页结果。
type catalogRead struct {
	ready   chan struct{}
	cancel  context.CancelFunc
	waiters int
	sampled atomic.Bool
	ids     []string
	err     error
}

// liveCatalog 只合并时间重叠的同一版本查询。共享读取采用独立的固定时限，
// 每位客户继续服从各自的父请求总预算，最后一位客户离开时立即取消上游。
func (s *Server) liveCatalog(ctx context.Context, r upstreamRoute, window time.Duration) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := catalogReadKey{
		provider: r.Provider, route: r.ID, origin: r.Origin, host: r.Host, credential: s.digest("catalog", r.Key),
		revision: r.Revision, generation: r.Generation, protocol: r.Protocol, window: window,
	}
	reads := &s.catalogs
	reads.mu.Lock()
	f := reads.pending[key]
	if f == nil {
		if reads.pending == nil {
			reads.pending = make(map[catalogReadKey]*catalogRead)
		}
		probeCtx, cancel := context.WithTimeout(context.Background(), window)
		f = &catalogRead{ready: make(chan struct{}), cancel: cancel}
		reads.pending[key] = f
		go func() {
			defer cancel()
			f.ids, f.err = s.routeCatalog(probeCtx, r, nil)
			reads.mu.Lock()
			// 所有等待者可能均已取消，随后已有同键的新探测。旧结果不得移除新任务。
			if reads.pending[key] == f {
				delete(reads.pending, key)
			}
			close(f.ready)
			reads.mu.Unlock()
		}()
	}
	f.waiters++
	reads.mu.Unlock()

	select {
	case <-ctx.Done():
		reads.mu.Lock()
		f.waiters--
		last := f.waiters == 0 && reads.pending[key] == f
		if last {
			delete(reads.pending, key)
		}
		reads.mu.Unlock()
		if last {
			f.cancel()
		}
		return nil, ctx.Err()
	case <-f.ready:
		// 客户取消或总预算耗尽不计故障。多位等待者观察到同一失败时只记一个样本。
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if f.sampled.CompareAndSwap(false, true) {
			s.healthSignal(r, true, f.err == nil)
		}
		return f.ids, f.err
	}
}
