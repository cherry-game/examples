package checkCenter

import (
	"sync"
	"time"

	cherryFacade "github.com/cherry-game/cherry/facade"
	cherryLogger "github.com/cherry-game/cherry/logger"
	rpcCenter "github.com/cherry-game/examples/demo_cluster/internal/rpc/center"
)

// Component 启动时,检查center节点是否存活
//
// 【v1.8.x 生命周期】Application 启动顺序:
//
//	Set → Init → OnAfterInit → netParser.Load → running=1 → OnRunning
//
// 发现服务(nats 模式)的客户端在进入 Running 状态后(OnRunning 阶段)才开始注册心跳,
// 所以这里选择在 OnRunning 里启动后台协程轮询 center, 既不会与 discovery 注册互相等待,
// 也不会阻塞主协程(OnRunning 要求非阻塞)。OnStop 时关闭 stop 让轮询协程立即退出。
type Component struct {
	cherryFacade.ComponentBase

	stop     chan struct{} // 关闭信号, 由 OnStop 关闭
	stopOnce sync.Once
}

func New() *Component {
	return &Component{
		stop: make(chan struct{}),
	}
}

func (c *Component) Name() string {
	return "run_check_component"
}

// OnRunning 在应用进入运行状态后调用(主协程), 这里只启动后台协程, 不阻塞。
func (c *Component) OnRunning() {
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()

		for {
			if rpcCenter.Ping(c.App()) {
				cherryLogger.Info("center node is ready.")
				return
			}

			cherryLogger.Warn("center node connect fail. retrying in 2 seconds.")

			// 用 select 等待下一次重试, 应用停止时能立即退出而不是再等满一个周期
			select {
			case <-c.stop:
				return
			case <-ticker.C:
			}
		}
	}()
}

func (c *Component) OnStop() {
	c.stopOnce.Do(func() {
		close(c.stop)
	})
}
