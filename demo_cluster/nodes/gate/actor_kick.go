// ActorKick 每个网关节点上的"跨网关踢人" actor。
//
// 【为什么需要它】
// cherry v1.8.x 中, pomelo 前端为每条客户端连接创建一个独立 Agent Actor
// (actorID = sid, 路径 = "节点id.sid"), 不再有旧版 "节点id.user" 的解析器 actor。
// 当玩家在另一个网关登录(顶号)时, 本网关无法直接知道对端连接对应的 sid,
// 因此每个网关注册一个固定 actor(actorID = "playerKick")来接收广播:
// 收到 uid 后在本进程内按 uid 找到连接并踢下线。
package gate

import (
	"github.com/cherry-game/cherry/net/parser/pomelo"
	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/cherry-game/examples/demo_cluster/internal/code"
	"github.com/cherry-game/examples/demo_cluster/internal/pb"
)

const (
	ActorKickID = "playerKick" // ActorKick 的 actorID, 路径 = "<gate节点id>.playerKick"
)

type (
	// ActorKick 跨网关顶号通知 actor
	ActorKick struct {
		pomelo.ActorBase
	}
)

func (p *ActorKick) AliasID() string {
	return ActorKickID
}

// OnInit 注册远程函数, 供其他网关通过 Call 调用
func (p *ActorKick) OnInit() {
	p.Remote().Register("kickUID", p.kickUID)
}

// kickUID 按 uid 踢掉本网关上的连接
func (p *ActorKick) kickUID(req *pb.Int64) {
	if req.Value < 1 {
		return
	}

	agent, found := pomelo.GetAgentWithUID(req.Value)
	if !found {
		return
	}

	// Agent.Kick 会把 reason 交给当前序列化器编码, 再编码成 pomelo 踢人包发出
	agent.Kick(&cproto.I32{Value: code.PlayerDuplicateLogin}, true)
}
