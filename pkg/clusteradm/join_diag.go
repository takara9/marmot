package clusteradm

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// maxMarmotErrors は、join の失敗時に表示する、marmotd のエラーの最大件数。
const maxMarmotErrors = 3

// marmotErrors は、since 以降に marmot.service が出した ERROR レベルのログを、重複を除いて、
// 新しい方から最大 maxMarmotErrors 件、"msg: err" の形で返す。
// 診断のための best-effort であり、journalctl を実行できない場合は、何も返さない。
func (e *Env) marmotErrors(since time.Time) []string {
	if e.Run == nil {
		return nil
	}
	logs, err := e.Run("journalctl", "-u", MarmotUnit, "--since", fmt.Sprintf("@%d", since.Unix()), "--no-pager", "-o", "cat")
	if err != nil {
		return nil
	}
	lines := strings.Split(logs, "\n")
	seen := map[string]bool{}
	var found []string
	for i := len(lines) - 1; i >= 0 && len(found) < maxMarmotErrors; i-- {
		var entry struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
			Err   string `json:"err"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(lines[i])), &entry) != nil || entry.Level != "ERROR" {
			continue
		}
		text := entry.Msg
		if entry.Err != "" {
			text += ": " + entry.Err
		}
		if !seen[text] {
			seen[text] = true
			found = append(found, text)
		}
	}
	return found
}
