package httpapi

import (
	"sync"

	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// 派发服务的依赖注入放在这个文件里，这样 Deps、Server 和既有处理函数都不必改动：
// 装配方（main、control 或测试）在建好存储之后调用 RegisterDispatch 即可。
//
// 注册以存储实例为键，而不是进程级单例：一个进程里可以有多个控制服务实例
// （测试就是如此），每个实例只看得见自己那一份派发服务，也只有一个数据目录锁。

var dispatchRegistry sync.Map // *sqlite.Store -> *dispatch.Service

// RegisterDispatch 把一个派发服务绑定到使用该存储的 HTTP 入口。
//
// 没有注册时，派发相关端点返回 503：这个构建没有接入节点运行时，因此不能派发。
func RegisterDispatch(store *sqlite.Store, svc *dispatch.Service) {
	if store == nil || svc == nil {
		return
	}
	dispatchRegistry.Store(store, svc)
}

// UnregisterDispatch 解除绑定，用于测试清理与关闭。
func UnregisterDispatch(store *sqlite.Store) {
	if store == nil {
		return
	}
	dispatchRegistry.Delete(store)
}

// dispatchService 返回绑定到这个服务实例的派发服务；没有接入时为 nil。
func (s *Server) dispatchService() *dispatch.Service {
	if s.deps.Store == nil {
		return nil
	}
	value, ok := dispatchRegistry.Load(s.deps.Store)
	if !ok {
		return nil
	}
	svc, _ := value.(*dispatch.Service)
	return svc
}
