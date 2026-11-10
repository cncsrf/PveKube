// Package store 面板本地数据存储。
// 一期审计日志采用 append-only JSONL 文件（零依赖、可直接 grep）；
// 后续如需复杂查询可平滑替换为 SQLite，接口不变。
package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// MaxEntries 审计日志保留上限：超过后自动丢弃最旧的记录（个人使用，不做轮转归档）。
const MaxEntries = 1000

type AuditEntry struct {
	Time   time.Time `json:"time"`
	User   string    `json:"user"`
	Action string    `json:"action"`
	Target string    `json:"target"`
	Result string    `json:"result"` // 成功 / 失败
	Detail string    `json:"detail,omitempty"`
	IP     string    `json:"ip"`
}

type AuditStore struct {
	mu    sync.Mutex
	path  string
	f     *os.File
	lines int // 当前文件行数（内存计数，避免每次写入都读文件）
}

func OpenAudit(dataDir string) (*AuditStore, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "audit.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	s := &AuditStore{path: path, f: f}
	s.mu.Lock()
	s.lines = len(s.rawLinesLocked())
	s.mu.Unlock()
	if s.lines > MaxEntries {
		s.mu.Lock()
		s.trimLocked()
		s.mu.Unlock()
	}
	return s, nil
}

func (s *AuditStore) Add(e AuditEntry) error {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err = s.f.Write(append(b, '\n')); err != nil {
		return err
	}
	s.lines++
	if s.lines > MaxEntries {
		s.trimLocked()
	}
	return nil
}

// Reopen 重新打开日志文件。恢复备份会用 rename 替换 audit.jsonl（新 inode），
// 旧句柄会继续指向已删除的 inode 导致"日志写了但文件是空的"，所以恢复后必须调它。
func (s *AuditStore) Reopen() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f != nil {
		_ = s.f.Close()
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	s.f = f
	s.lines = len(s.rawLinesLocked())
	return nil
}

// Truncate 清空日志文件（个人使用，避免 jsonl 无限增长）；已打开的文件句柄是 O_APPEND，可继续写。
func (s *AuditStore) Truncate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.f.Sync()
	if err := os.Truncate(s.path, 0); err != nil {
		return err
	}
	s.lines = 0
	return nil
}

// List 分页返回（page 从 1 开始，倒序=最新在前）。
// keyword 对 action/target/user/ip 做包含匹配；result 做精确匹配（成功 / 失败）。
// 返回本页条目与过滤后的总条数。
func (s *AuditStore) List(page, size int, keyword, result string) ([]AuditEntry, int, error) {
	s.mu.Lock()
	lines := s.rawLinesLocked()
	s.mu.Unlock()

	kw := strings.ToLower(keyword)
	var hits []AuditEntry
	for i := len(lines) - 1; i >= 0; i-- { // 倒序：新记录在前
		var e AuditEntry
		if json.Unmarshal([]byte(lines[i]), &e) != nil {
			continue
		}
		if result != "" && e.Result != result {
			continue
		}
		if kw != "" && !strings.Contains(strings.ToLower(e.Action), kw) &&
			!strings.Contains(strings.ToLower(e.Target), kw) &&
			!strings.Contains(strings.ToLower(e.User), kw) &&
			!strings.Contains(strings.ToLower(e.IP), kw) {
			continue
		}
		hits = append(hits, e)
	}
	total := len(hits)
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 20
	}
	from := (page - 1) * size
	if from >= total {
		return []AuditEntry{}, total, nil
	}
	to := from + size
	if to > total {
		to = total
	}
	return hits[from:to], total, nil
}

// rawLinesLocked 读取全部非空行（调用方需持锁）。
func (s *AuditStore) rawLinesLocked() []string {
	f, err := os.Open(s.path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		if b := bytes.TrimSpace(sc.Bytes()); len(b) > 0 {
			out = append(out, string(b))
		}
	}
	return out
}

// trimLocked 只保留最新的 MaxEntries 条：临时文件 + rename 重写，再重开句柄（rename 会换 inode）。
func (s *AuditStore) trimLocked() {
	lines := s.rawLinesLocked()
	if len(lines) <= MaxEntries {
		s.lines = len(lines)
		return
	}
	lines = lines[len(lines)-MaxEntries:]
	tmp := s.path + ".tmp"
	var buf bytes.Buffer
	for _, l := range lines {
		buf.WriteString(l)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return
	}
	if s.f != nil {
		_ = s.f.Close()
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	s.f = f
	s.lines = len(lines)
}
