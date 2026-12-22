package rpcGame

import (
	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	cproto "github.com/cherry-game/cherry/net/proto"
	sessionKey "github.com/cherry-game/examples/demo_cluster/internal/session_key"
)

const (
	playerActor = "player"
)

const (
	sessionClose = "sessionClose"
)

// SessionClose 如果session已登录，则调用rpcGame.SessionClose() 告知游戏服
func SessionClose(app cfacade.IApplication, session *cproto.Session) {
	nodeID := session.GetString(sessionKey.ServerID)
	if nodeID == "" {
		clog.Warnf("Get server id fail. session = %s", session.Sid)
		return
	}

	// 目标：game 节点上的玩家子 actor "game节点id.player.<玩家uid>"
	targetPath := cfacade.NewChildPath(nodeID, playerActor, session.Uid)
	app.ActorSystem().Call("", targetPath, sessionClose, nil)
}
