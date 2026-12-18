// Package version 保存构建期注入的版本信息。
package version

// 这些变量通过 -ldflags "-X ..." 在构建时覆盖。
var (
	// Version 是节点端版本号。
	Version = "0.2.1-dev"
	// Commit 是构建时的 git 提交号。
	Commit = "unknown"
	// BuildTime 是构建时间（UTC RFC3339）。
	BuildTime = "unknown"
)

// FRP 是节点端绑定的 frp 版本，用于和后端协商以及自检。
const FRP = "v0.61.0-22frp2"
