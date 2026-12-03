// gen 把 daemontext.English 写成手机控制台用的 remote/web/daemon_texts.js。
// 在 daemontext 目录里由 go generate 运行。
package main

import (
	"log"
	"os"
	"path/filepath"

	"github.com/echoVic/hivetty/daemontext"
)

func main() {
	path := filepath.Join("..", filepath.FromSlash(daemontext.PhoneScriptPath))
	if err := os.WriteFile(path, daemontext.PhoneScript(), 0o644); err != nil {
		log.Fatal(err)
	}
}
