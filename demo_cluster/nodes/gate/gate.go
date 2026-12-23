// gate 节点: 网关, 唯一直接面对客户端连接的业务节点。
//
// 它承担三件事:
//
//	连接管理  维护每个客户端连接的 Agent, 断线时清理
//	登录校验  校验 token, 绑定 uid, 处理重复登录(顶号)
//	消息转发  按 route 决定消息留在本地处理, 还是转发给 game 节点
//
// 监听两个端口:
//
//	:10011  tcp        给 robot_client 压测机器人用
//	:10010  websocket  给 h5 客户端用(取自配置里本节点的 address)
//
// 可以横向扩展: 再起一个 nodeID 为 gc-gate-2 的实例即可, 配置里 gate 的
// node_id 写的是正则 "^gc-gate-\\d+$"。多个网关之间的顶号靠 ActorKick 互相通知。
package gate

import (
	"encoding/binary"
	"time"

	"github.com/cherry-game/cherry"
	cfacade "github.com/cherry-game/cherry/facade"
	cconnector "github.com/cherry-game/cherry/net/connector"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	"github.com/cherry-game/cherry/net/parser/simple"
	cherryGops "github.com/cherry-game/components/gops"
	checkCenter "github.com/cherry-game/examples/demo_cluster/internal/component/check_center"
	discoveryLog "github.com/cherry-game/examples/demo_cluster/internal/component/discovery_log"
	"github.com/cherry-game/examples/demo_cluster/internal/data"
)

// Run 运行gate节点
// gate 主要用于对外提供网络连接、管理用户连接、消息转发
func Run(profileFilePath, nodeID string) {
	// 创建一个cherry实例。isFrontend 为 true: 只有前端节点才能挂连接器接收客户端连接。
	app := cherry.Configure(
		profileFilePath,
		nodeID,
		true,
		cherry.Cluster,
	)

	// 设置网络数据包解析器
	netParser := buildPomeloParser(app)
	//netParser := buildSimpleParser(app)
	app.SetNetParser(netParser)

	app.Register(cherryGops.New())
	// 注册 discovery 连接状态事件日志组件
	app.Register(discoveryLog.New())
	// 注册检则中心服组件，用于检则中心服是否先启动
	app.Register(checkCenter.New())
	// 注册数据配表组件，具体详见data-config的使用方法和参数配置
	app.Register(data.New())

	// 注册业务 actor。
	//
	// 【v1.8.x】每个客户端连接本身就是一个独立的 Agent Actor(由 Gate 在连接接入时创建,
	// actorID = sid, 路径 = "节点id.sid")；这里额外注册的 ActorKick 是全节点唯一的
	// 网关踢人 actor, 用来接收其他网关发来的"顶号"通知。
	app.AddActors(
		&ActorKick{},
	)

	//启动cherry引擎
	app.Startup()
}

// buildPomeloParser 构建 pomelo 协议的解析器(示例实际使用的方案)。
//
// pomelo 是网易开源的游戏网络协议, h5 客户端和压测机器人用的都是它。
// "解析器"(INetParser)负责: 连接器管理、协议编解码、创建 Agent 与 Agent Actor、
// 把解码后的 route + 消息体交给路由函数。
func buildPomeloParser(app *cherry.AppBuilder) cfacade.INetParser {
	// 【v1.8.x】pomelo.NewGate(app) 取代了旧版的 pomelo.NewActor("user"):
	//   - Gate 本身不再是 actor, 只负责协议配置、连接器与"每连接 Agent Actor"的装配
	//   - 客户端连接对应的 actor 由 Gate 在接入时创建: actorID = sid, 路径 = "节点id.sid"
	//   - 不再有 "节点id.user" 解析器 actor, 也没有 "节点id.user.<sid>" 子 actor
	gate := pomelo.NewGate(app)

	// 协议参数必须在 Gate.Load()(引擎启动时自动调用)之前配置完成, 运行期不可变。
	gate.Command().SetHeartbeat(60 * time.Second) // 心跳间隔, 握手时下发给客户端
	gate.Command().SetWriteBacklog(64)            // 写缓冲积压数量
	gate.Command().SetReadMaxPacketSize(1 << 20)  // 读包上限(默认 16MB)
	gate.Command().SetWriteMaxPacketSize(1 << 20) // 写包上限(默认 16MB)
	// 设置数据路由函数
	gate.Command().SetOnDataRoute(onPomeloDataRoute)

	//创建一个tcp监听，用于client/robot压测机器人连接网关tcp
	gate.AddConnector(cconnector.NewTCP(":10011"))
	//再创建一个websocket监听，用于h5客户端建立连接
	gate.AddConnector(cconnector.NewWS(app.Address()))

	// 【v1.8.x】为每条新连接创建自定义的 Agent Actor。
	//
	// 工厂函数在 agent.Run() 之前被同步调用, 因此 ActorAgent 内部可以安全地
	// 注册 Agent.AddOnClose(断线回调)。默认的 pomelo.NewAgentActor 已处理
	// response / push / kick 下发消息, ActorAgent 在其基础上扩展了登录与顶号逻辑。
	gate.SetNewAgentFunc(func(agent *pomelo.Agent) cfacade.IActorHandler {
		return NewActorAgent(agent)
	})

	return gate
}

// buildSimpleParser 构建简单的网络数据包解析器(备用方案, 当前未启用)
//
// 这是 cherry simple 解析器的用法参考, 需要时把 Run() 中的
// `netParser := buildPomeloParser(app)` 换成 `buildSimpleParser(app)` 即可。
// 与 pomelo 的区别: simple 走的是"消息号(mid)"而不是 route 字符串,
// 需要先用 AddNodeRoute 把消息号映射到目标 actor 和函数上。
//
// 注意: simple 解析器自身是一个 actor(这里的 "user"), 每条连接会在其下创建子 actor,
// 业务需要在自己的 SetOnNewAgent 回调里创建子 actor 并注册消息处理函数
// (h5 客户端与压测机器人使用 pomelo 协议, 因此这里只演示解析器配置)。
func buildSimpleParser(app *cherry.AppBuilder) cfacade.INetParser {
	agentActor := simple.NewActor(app, "user")
	agentActor.AddConnector(cconnector.NewTCP(":10011"))
	agentActor.AddConnector(cconnector.NewWS(app.Address()))

	// 设置大头&小头
	agentActor.SetEndian(binary.LittleEndian)
	// 设置心跳时间
	agentActor.SetHeartbeatTime(60 * time.Second)
	// 设置积压消息数量
	agentActor.SetWriteBacklog(64)
	// 设置单条消息的数据长度上限
	agentActor.SetMaxDataLength(64 * 1024)

	// 设置消息节点路由(建议配合data-config组件进行使用)
	// mid = 1 的消息路由到 gate节点.user 的 login 函数上
	agentActor.AddNodeRoute(1, &simple.NodeRoute{
		NodeType: "gate",
		ActorID:  "user",
		FuncName: "login",
	})

	return agentActor
}
