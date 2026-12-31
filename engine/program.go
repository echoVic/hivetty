package engine

import "os"

// programPath 由 SetProgramPath 在启动时设一次，之后只读。
var programPath string

// ProgramPath 返回本程序对外该用的路径：写进 hook 和 shim 的、报给界面的都是它。
// daemon 实际从自己的副本运行（见 daemon_copy_darwin.go），副本随 daemon 换代，不能写给别人用，
// 这时返回的是应用里的那个程序。
func ProgramPath() (string, error) {
	if programPath != "" {
		return programPath, nil
	}
	return os.Executable()
}

// SetProgramPath 指定 ProgramPath 返回什么，在启动时、起其他 goroutine 之前调用。
func SetProgramPath(path string) { programPath = path }
