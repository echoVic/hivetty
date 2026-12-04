package engine

import (
	"io"
	"time"
)

// imagePasteGap 是逐张粘贴图片路径时，每张之后等待的时间。
//
// agent 只在一次粘贴恰好是一条图片路径时才把它当成图片：2026-12-04 用 Claude Code 2.1.336 实测，
// 单独粘贴的路径会变成 [Image #N]，用时 20–40 ms（3.4 MB 的 JPEG 也一样）；路径和正文混在一次粘贴里
// 则原样留成文字。Codex 也只在整次粘贴是一条路径时附上图片。
const imagePasteGap = 100 * time.Millisecond

// writePastes 先逐张粘贴图片路径，再粘贴正文（为空时跳过），submit 为真时最后回车。
// 没有图片时与原来的「一次 bracketed paste + 回车」完全相同。
func writePastes(w io.Writer, images []string, text string, submit bool) error {
	for _, p := range images {
		if _, err := w.Write(bracketedPaste(p)); err != nil {
			return err
		}
		time.Sleep(imagePasteGap)
	}
	if text != "" {
		if _, err := w.Write(bracketedPaste(text)); err != nil {
			return err
		}
	}
	if !submit {
		return nil
	}
	time.Sleep(30 * time.Millisecond)
	_, err := w.Write([]byte("\r"))
	return err
}
