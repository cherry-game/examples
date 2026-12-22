// ActorAgent: 每条客户端连接对应一个实例, 是"这条连接"在网关侧的全部状态。
//
// 【v1.8.x】pomelo.Gate 在接入新连接时会:
//  1. 创建 Agent(代表这条连接)
//  2. 调用 SetNewAgentFunc 工厂得到本连接的 actor handler
//  3. 以 sid 为 actorID 创建独立 Actor, 路径是 "<节点id>.<sid>"
//  4. 启动 Agent 的读写协程
//
// 默认的 pomelo.AgentActor 已经注册了 response / push / kick 三个下发 handler,
// 我们嵌入它并补充网关业务: 登录、写入 session、断线清理与顶号处理。
package gate

import (
	ccode "github.com/cherry-game/cherry/code"
	cstring "github.com/cherry-game/cherry/extend/string"
	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/cherry-game/examples/demo_cluster/internal/code"
	"github.com/cherry-game/examples/demo_cluster/internal/data"
	"github.com/cherry-game/examples/demo_cluster/internal/pb"
	rpcCenter "github.com/cherry-game/examples/demo_cluster/internal/rpc/center"
	sessionKey "github.com/cherry-game/examples/demo_cluster/internal/session_key"
	"github.com/cherry-game/examples/demo_cluster/internal/token"
)

type (
	// ActorAgent 每个网络连接对应一个ActorAgent
	ActorAgent struct {
		pomelo.AgentActor      // 组合通用 agent actor: 单连接 response/push/kick
		closing           bool // 防止断线清理重复执行
	}
)

// NewActorAgent 创建连接专属的 actor。由 Gate.SetNewAgentFunc 在 agent.Run() 之前同步调用。
func NewActorAgent(agent *pomelo.Agent) *ActorAgent {
	a := &ActorAgent{
		AgentActor: *pomelo.NewAgentActor(agent),
	}

	// 【v1.8.x 约定】AddOnClose 必须在连接工厂中、agent.Run() 之前同步注册;
	// 回调运行在连接的写协程上, 只能向 actor 投递消息, 不能直接读写 actor 字段。
	agent.AddOnClose(a.onSessionClose)

	return a
}

// OnInit 注册本连接需要处理的消息。
func (p *ActorAgent) OnInit() {
	// 先注册通用 AgentActor 的 response / push / kick 三个下发 handler
	p.AgentActor.OnInit()

	// Local: 客户端消息经路由后投递进来(route.go 里的 LocalDataRoute)
	p.Local().Register("login", p.login)

	// Remote: 被其他 actor 用 Call/CallWait 调用进来。
	// 注意即使是同节点的调用也走 Remote —— 所以别按"本地/远程"去理解,
	// 应该理解成"按路由投递"和"按函数调用"这两条不同的通道。
	p.Remote().Register("setSession", p.setSession)
	p.Remote().Register("closeAgent", p.closeAgent)
}

// setSession 把 game 节点算出来的会话数据写回这条连接。
//
// 谁调用它? 玩家在 game 节点进入游戏后, game 侧会回调网关对应的 ActorAgent,
// 把 PlayerID 之类写进来。写进来的值会随之后的每条消息一起(作为 session 快照)带到 game 节点,
// route.go 里的 session.Contains(sessionKey.PlayerID) 判断的就是它。
//
// 参数里没有 session, 因为这是被 Call 调用的, 调用方只传了一个 pb.StringKeyValue。
func (p *ActorAgent) setSession(req *pb.StringKeyValue) {
	if req.Key == "" {
		return
	}

	// 【v1.8.x】通过嵌入的 AgentActor 直接拿到本连接对应的 Agent, 无需再按 sid 反查。
	p.Agent().SetData(req.Key, req.Value)
}

// login 用户登录，验证帐号 (*pb.LoginResponse, int32)
//
// 这是客户端连上网关后必须发的第一条协议(gate.user.login), 做四件事:
//
//  1. 校验 token 是否合法、是否过期
//  2. 校验 pid(渠道包 id)是否在配表里
//  3. 到 center 节点换取 uid(同一平台账号始终是同一个 uid)
//  4. 把 uid 绑到这条连接上, 并处理"顶号"
func (p *ActorAgent) login(session *cproto.Session, req *pb.LoginRequest) {
	agent := p.Agent()

	// 验证token
	userToken, errCode := p.validateToken(req.Token)
	if code.IsFail(errCode) {
		agent.Response(session, errCode)
		return
	}

	// 验证pid是否配置
	sdkRow := data.SdkConfig.Get(userToken.PID)
	if sdkRow == nil {
		agent.ResponseCode(session, code.PIDError, true)
		return
	}

	// 根据token带来的sdk参数，从中心节点获取uid。
	// 这是一次跨节点的 rpc 调用(CallWait), 会阻塞本 actor 直到 center 返回。
	uid, errCode := rpcCenter.GetUID(p.App(), sdkRow.SdkId, userToken.PID, userToken.OpenID)
	if uid == 0 || code.IsFail(errCode) {
		agent.ResponseCode(session, code.AccountBindFail, true)
		return
	}

	// 把 uid 绑定到这条连接。
	// 如果该 uid 之前已经在别的连接上登录过, 返回的 oldAgent 就是那条旧连接(顶号场景)。
	oldAgent, err := pomelo.Bind(session.Sid, uid)
	if err != nil {
		agent.ResponseCode(session, code.AccountBindFail, true)
		clog.Warn(err)
		return
	}

	// 挤掉本网关上的旧连接
	if oldAgent != nil {
		oldAgent.Kick(&cproto.I32{Value: code.PlayerDuplicateLogin}, true)
	}

	// 通知其他网关节点, 把它们上面同一个 uid 的旧连接也踢掉
	p.checkGateSession(uid)

	// 把登录上下文写进这条连接, 之后每条消息的 session 快照都会带上它们。
	// route.go 里读的 ServerID 就是这里写进去的。
	agent.SetData(sessionKey.ServerID, cstring.ToString(req.ServerId))
	agent.SetData(sessionKey.PID, cstring.ToString(userToken.PID))
	agent.SetData(sessionKey.OpenID, userToken.OpenID)

	response := &pb.LoginResponse{
		Uid:    uid,
		Pid:    userToken.PID,
		OpenId: userToken.OpenID,
	}

	agent.Response(session, response)
}

// validateToken 校验客户端带来的 base64 token。
//
// 返回 (解析出的 token, 错误码)。错误码为 code.OK 表示通过。
func (p *ActorAgent) validateToken(base64Token string) (*token.Token, int32) {
	userToken, ok := token.DecodeToken(base64Token)
	if !ok {
		return nil, code.AccountTokenValidateFail
	}

	platformRow := data.SdkConfig.Get(userToken.PID)
	if platformRow == nil {
		return nil, code.PIDError
	}

	// 用配表里的 salt 重新算一次签名, 与 token 里带的比对
	statusCode, ok := token.Validate(userToken, platformRow.Salt)
	if !ok {
		return nil, statusCode
	}

	return userToken, code.OK
}

// checkGateSession 遍历"其他网关节点", 让它们把这个 uid 的旧连接踢掉。
//
// 多网关部署时, 同一个账号可能之前连的是 gate-2, 现在连到了 gate-1,
// 光在本地踢是不够的, 必须广播给所有同类节点。
//
// 【v1.8.x】旧版会把消息发给对端网关的解析器 actor("节点id.user"),
// 由它按 uid 查找连接。新版每条连接是独立 Agent Actor, 没有统一的解析器 actor,
// 因此每个网关额外注册一个 ActorKick(actorID = "playerKick")来承接这类广播。
func (p *ActorAgent) checkGateSession(uid cfacade.UID) {
	// Discovery() 是发现服务, 拿到的就是 master 维护的节点列表。
	// 这里取"所有 gate 节点(除了自己)"。
	members := p.App().Discovery().ListByType(p.App().NodeType(), p.App().NodeID())
	for _, member := range members {
		// 目标是对端网关的 ActorKick, 它收到后按 uid 查找本网关上的连接并踢掉
		targetPath := cfacade.NewPath(member.GetNodeID(), ActorKickID)
		p.Call(targetPath, "kickUID", &pb.Int64{
			Value: uid,
		})
	}
}

// onSessionClose 当 agent 关闭时被触发(运行在连接的写协程上)。
//
// 【v1.8.x 约定】框架不会自动回收连接对应的 Agent Actor, 需要业务在连接关闭后
// 自投递一条消息给 actor, 在 actor 自己的 goroutine 上完成清理并调用 Exit()。
func (p *ActorAgent) onSessionClose(_ *pomelo.Agent) {
	if ccode.IsFail(p.Call(p.PathString(), "closeAgent", nil)) {
		// actor 已经不可达(例如正在停机), 直接退出兜底
		p.Exit()
	}
}

// closeAgent 断线清理, 运行在 ActorAgent 自己的 goroutine 上。
func (p *ActorAgent) closeAgent() {
	// 防止重复执行(Exit 排空期间可能收到重复的 closeAgent)
	if p.closing {
		return
	}
	p.closing = true

	agent := p.Agent()

	// 没走过 login 的连接不会写 ServerID, 直接退出即可
	serverId := agent.GetData(sessionKey.ServerID)
	if serverId != "" {
		// 通知game节点关闭session
		if childId := cstring.ToString(agent.UID()); childId != "" {
			// 目标是 game 节点上的那个玩家子 actor: "game节点id.player.玩家uid"
			targetPath := cfacade.NewChildPath(serverId, "player", childId)
			p.Call(targetPath, "sessionClose", nil)
		}
	}

	clog.Infof("sessionClose path = %s", p.Path())

	// actor 退出后, 它占用的 goroutine 与 actorMap 条目会被框架回收。
	p.Exit()
}
