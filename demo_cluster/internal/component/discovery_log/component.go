package discoveryLog

import (
	cherryFacade "github.com/cherry-game/cherry/facade"
	cherryLogger "github.com/cherry-game/cherry/logger"
)

// Component 监听 discovery 连接状态事件并打印日志。
//
// 演示 IDiscovery 连接状态监听的用法：
//   - 首次连接成功触发 OnConnect
//   - 已连接状态下断开触发 OnDisconnect
//   - 断开后重新连接成功触发 OnReconnect
//
// 监听在 Init 阶段注册（早于 OnRunning），因此能收到首次 OnConnect 事件。
type Component struct {
	cherryFacade.ComponentBase
}

func New() *Component {
	return &Component{}
}

func (c *Component) Name() string {
	return "discovery_log_component"
}

func (c *Component) Init() {
	discovery := c.App().Discovery()
	if discovery == nil {
		return
	}

	discovery.OnConnect(func(app cherryFacade.IApplication) {
		cherryLogger.Infof("[discovery event] connected (first). [nodeID = %s, mode = %s]", app.NodeID(), app.Discovery().Mode())
	})
	discovery.OnDisconnect(func(app cherryFacade.IApplication) {
		cherryLogger.Warnf("[discovery event] disconnected. [nodeID = %s, mode = %s]", app.NodeID(), app.Discovery().Mode())
	})
	discovery.OnReconnect(func(app cherryFacade.IApplication) {
		cherryLogger.Infof("[discovery event] reconnected. [nodeID = %s, mode = %s]", app.NodeID(), app.Discovery().Mode())
	})
}
