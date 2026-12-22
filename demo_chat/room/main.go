// 这是一个单节点多人聊天室示例, 也是 cherry 引擎最精简的入门程序。
// 建议按下面的顺序读这个文件:
//
//  1. cherry.Configure(...)  创建应用, 先弄清 nodeID / nodeType / isFrontend / nodeMode 四个概念
//  2. pomelo.NewGate(app)    创建 pomelo 前端, 理解 "一条客户端连接 = 一个 Agent + 一个独立 Agent Actor"
//  3. 注册业务 actor(room), 理解 actor 路径, 以及 Local 消息与 Remote 消息的区别
//  4. app.Startup() 之后引擎做了什么
//
// 配套的 h5 客户端在 ../static/index.html, 通过 pomelo 协议的 websocket 连到 :34590。
package main

import (
	"time"

	"github.com/cherry-game/cherry"
	ccode "github.com/cherry-game/cherry/code"
	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	cactor "github.com/cherry-game/cherry/net/actor"
	cconnector "github.com/cherry-game/cherry/net/connector"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	pmessage "github.com/cherry-game/cherry/net/parser/pomelo/message"
	cserializer "github.com/cherry-game/cherry/net/serializer"
	cgin "github.com/cherry-game/components/gin"
)

// main 启动聊天室服务。
//
// 启动后可以观察到两个监听端口:
//   - :34590  websocket, 客户端(游戏/聊天)连这里
//   - :8081   http,      用来托管 h5 静态页面, 浏览器打开 http://127.0.0.1:8081/ 即可
func main() {
	// Configure 会读取 profile 配置文件并创建应用。四个参数的含义:
	//
	//	path        profile 配置文件的路径(相对当前进程的工作目录)
	//	nodeID      本节点的唯一 id
	//	isFrontend  是否前端节点。前端节点才允许挂 connector(网络连接器)接收客户端连接;
	//	            纯逻辑节点传 false
	//	nodeMode    运行模式。Standalone(单进程单节点) 或 Cluster(多进程多节点, 需要 nats)
	//
	// profile 文件里还通过 nodeID 反查本节点属于哪个 nodeType(见下面 Gate 与路由的说明)。
	app := cherry.Configure(
		"../../config/demo-chat.json", // path       profile配置的文件路径
		"room-1",                      // nodeID     节点id,每个节点都有唯一的节点id，并且他们归属于某一个节点类型(nodeType)
		true,                          // isFrontend 节点为前端类型，则可使用connector连接器组件
		cherry.Standalone,             // nodeMode   单节点模式
	)

	// 设置数据序列化的方式。系统默认是 protobuf;
	// 这个示例为了配合网页端调试方便, 改用 json。
	//
	//	json      cserializer.NewJSON()
	//	protobuf  cserializer.NewProtobuf()
	app.SetSerializer(cserializer.NewJSON())

	// 【v1.8.x】调整 ActorSystem 的全局参数(可选)。
	// 框架默认值: CallTimeout=3s、ArrivalTimeout=100ms、ExecutionTimeout=100ms。
	// 这里演示如何按业务需要放大同步调用的超时与处理耗时告警阈值;
	// 必须在 app.Startup() 之前调用, 启动后调用会被忽略。
	app.SetActorOptions(
		cactor.WithCallTimeout(5*time.Second), // CallWait 等待回复的超时
		cactor.WithExecutionTimeout(200),      // 单条消息处理超过该毫秒数时打告警日志
	)

	// 【v1.8.x】创建 pomelo 前端。
	//
	// 旧版(v1.6.x)的 pomelo.NewActor("user") 已移除, 现在统一使用 pomelo.NewGate(app):
	//   - Gate 不再是 actor, 而是"协议配置 + 连接器 + 每条连接的 Agent Actor"的组装器
	//   - Gate 实现 INetParser 接口, 直接交给 app.SetNetParser(gate)
	//   - 客户端连接的收发与路由由框架的 Agent / AgentActor 完成
	gate := pomelo.NewGate(app)

	// 配置协议参数。Command 是"构造期配置、运行期不可变"的:
	// 下面这些 Set* 必须在引擎调用 Gate.Load()(启动阶段自动执行)之前完成。
	//
	// 这些配置对应 pomelo 客户端的握手与心跳行为, 也可以按需调整:
	gate.Command().SetHeartbeat(60 * time.Second) // 心跳间隔, 握手时下发给客户端
	gate.Command().SetWriteBacklog(64)            // 写缓冲积压的待发消息数量
	gate.Command().SetReadMaxPacketSize(1 << 20)  // 读包上限, 默认 16MB; 超出时返回 PacketSizeExceed
	gate.Command().SetWriteMaxPacketSize(1 << 20) // 写包上限, 默认 16MB

	// 设置数据路由函数: 客户端发来的每条业务消息都会先经过它, 由它决定"交给谁处理"。
	gate.Command().SetOnDataRoute(onDataRoute)

	// 添加 websocket 连接器, 监听 :34590。
	// 根据业务需要可以同时添加多个不同类型的连接器, 例如:
	//
	//	gate.AddConnector(cconnector.NewTCP(":10011"))
	gate.AddConnector(cconnector.NewWS(":34590"))

	// 【v1.8.x】注入自定义的"每连接 Actor"工厂。
	//
	// 引擎每接受一条新连接, 就会:
	//  1. 创建 Agent(代表这条连接)
	//  2. 创建并启动一个独立 Agent Actor(actorID = sid, 路径 = "节点id.sid")
	//  3. 启动 Agent 的读写协程
	//
	// SetNewAgentFunc 的工厂函数在 agent.Run() 之前被同步调用,
	// 因此是注册断线回调 Agent.AddOnClose 的唯一正确时机。
	// 默认的 pomelo.NewAgentActor 已经处理 response/push/kick,
	// 这里返回自定义子类, 额外负责断线通知与 actor 自身退出。
	gate.SetNewAgentFunc(func(agent *pomelo.Agent) cfacade.IActorHandler {
		return newAgentActor(agent)
	})

	// 把解析器交给引擎。引擎在启动时会据此绑定连接器、初始化协议并开始监听端口。
	app.SetNetParser(gate)

	// 注册业务 actor。
	//
	// actor 是 cherry 里的最小并发单元: 每个 actor 有独立的 goroutine 和消息队列,
	// 同一个 actor 上的消息是串行处理的, 因此 actor 内部的字段不需要加锁。
	// 这里的 room actor 负责维护"房间里的用户列表", 定义见 actor_room.go。
	app.AddActors(
		&actorRoom{},
	)

	// 启动http server
	httpServerComponent(app)

	// 启动引擎。
	// 这一步会依次: 初始化各组件 -> 组件 OnAfterInit -> 加载网络解析器并开始监听 -> 阻塞主 goroutine,
	// 直到收到退出信号。
	app.Startup()
}

// onDataRoute 数据路由: 决定客户端发来的消息交给哪个 actor 的哪个函数处理。
//
// pomelo 的 route 字符串形如 "room.room.login", 由点号分成三段:
//
//	第一段 nodeType   期望由哪种节点处理(room / gate / game ...)
//	第二段 handleName handler 名字, 决定把消息投给哪个 actor
//	第三段 method     消息里的方法名(实际分发时框架按 msg.Route 再决定具体函数)
//
// 本示例只有单个节点, 所有消息的 nodeType 都是 room。
// 目标 actor 路径是两段式 "节点id.handleName" -> "room-1.room"。
func onDataRoute(agent *pomelo.Agent, route *pmessage.Route, msg *pmessage.Message) {
	// 为这条消息构造一个 session(会话上下文)。
	//
	// 关键概念: session 不是"一条长连接的状态", 而是"这一条消息的快照"。
	// 每个消息都会新建一个 session, 里面带着这条连接的 sid/uid/agentPath 和
	// 连接上暂存的键值对(agent.SetData 写进去的那些)。
	// 这样做的原因是: 连接的读写发生在多个 goroutine 上, 每消息一份快照可以避免并发读写同一份数据。
	session := agent.NewSession(msg.ID)

	// 登录消息是唯一允许"还没绑定 uid"就发送的消息, 所以要单独处理。
	// 其余消息都必须先登录, 否则拒绝。
	if msg.Route == "room.room.login" {
		targetPath := cfacade.NewPath(agent.NodeID(), route.HandleName())
		pomelo.LocalDataRoute(agent, route, msg, targetPath)
		return
	}

	// session未绑定uid，拒绝处理并回一个错误码响应
	if !session.IsBind() {
		agent.ResponseCode(session, ccode.SessionUIDNotBind, true)
		return
	}

	// 其余业务消息投给房间 actor 本身, 由房间统一处理, 比如记账、广播。
	targetPath := cfacade.NewPath(agent.NodeID(), route.HandleName())
	pomelo.LocalDataRoute(agent, route, msg, targetPath)
}

// agentActor 是本示例的"每连接 Actor"。
//
// 【v1.8.x】pomelo.Gate 为每条客户端连接创建一个独立 Actor:
//   - actorID = sid, 路径 = "节点id.sid" (例如 room-1.<sid>)
//   - 默认的 pomelo.AgentActor 已经注册了 response / push / kick 三个下发 handler
//
// 嵌入 pomelo.AgentActor 后, 我们只需要补充两件事:
//  1. 断线通知: 连接关闭时告诉 room actor 把该用户从房间列表里删掉
//  2. 断线后让本 actor 退出: 框架约定连接 Actor 的生命周期由业务负责,
//     不退出的话它会一直留在 actorSystem 里直到进程结束
type agentActor struct {
	pomelo.AgentActor
}

// newAgentActor 在连接创建时(agent.Run 之前)被 Gate 同步调用。
func newAgentActor(agent *pomelo.Agent) *agentActor {
	a := &agentActor{
		AgentActor: *pomelo.NewAgentActor(agent),
	}

	// 注册连接关闭回调。
	// 注意: AddOnClose 只能在 agent 启动之前调用, 工厂函数正是唯一符合契约的位置;
	// 回调运行在连接的写协程上, 只能做"向 actor 投递消息"这类轻量动作。
	agent.AddOnClose(a.onClose)

	return a
}

// OnInit 在 actor 开始处理消息之前调用一次。
func (p *agentActor) OnInit() {
	// 保留默认的 response / push / kick 三个下发 handler
	p.AgentActor.OnInit()

	// 注册断线后的清理函数(通过自投递远程消息触发)
	p.Remote().Register("closeAgent", p.closeAgent)
}

// onClose 在连接关闭时被调用(运行在连接的写协程, 不是 actor 的 goroutine)。
//
// 不要在这里直接读写 actor 字段 —— 正确做法是向自己的 actor 发消息,
// 让清理逻辑在 actor 自己的 goroutine 上串行执行。
func (p *agentActor) onClose(_ *pomelo.Agent) {
	// 调用自己 actor 上的 closeAgent 函数; 如果 actor 已经不可达(例如正在停机), 直接退出兜底
	if ccode.IsFail(p.Call(p.PathString(), "closeAgent", nil)) {
		p.Exit()
	}
}

// closeAgent 真正的断线清理, 运行在本 actor 的 goroutine 上。
func (p *agentActor) closeAgent() {
	agent := p.Agent()

	// 没绑定过 uid 的连接说明还没登录过, 不需要通知房间
	if agent.IsBind() {
		// 发送玩家断开连接的消息给 room actor (".room" 表示本节点上的 room actor)
		req := &Int64{
			Value: agent.UID(),
		}
		p.Call(".room", "exit", req)

		clog.Debugf("[sid = %s,uid = %d] session disconnected.",
			agent.SID(),
			agent.UID(),
		)
	}

	// actor 退出后, 它占用的 goroutine 与 actorMap 条目会被框架回收。
	p.Exit()
}

// 为了省事，构造一个http server用于部署我们的客户端h5静态文件
func httpServerComponent(app *cherry.AppBuilder) {
	// 启动后访问 http://127.0.0.1:8081/ 即可
	httpComp := cgin.New("web", "127.0.0.1:8081")
	// http server使用gin组件搭建，这里增加一个RecoveryWithZap中间件
	httpComp.Use(cgin.RecoveryWithZap(true))

	// 直接映射h5客户端静态文件到根目录
	httpComp.Static("/", "../static/")
	// 把http server组件注册到cherry引擎中
	//
	// "组件(component)" 是引擎的可插拔单元, 有 Init / OnAfterInit / OnRunning / OnStop 等生命周期回调,
	// 可以按名字 App().Find("组件名") 取到。定时器、数据库、http 服务在 cherry 里都是组件。
	app.Register(httpComp)
}
