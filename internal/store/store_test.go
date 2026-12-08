package store

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"state-maestro/internal/fsm"
)

func TestDSNEscapesPath(t *testing.T) {
	q := url.Values{}
	q.Set("_txlock", "immediate")
	for _, p := range []string{"busy_timeout(5000)", "foreign_keys(ON)", "journal_mode(WAL)", "synchronous(NORMAL)"} {
		q.Add("_pragma", p)
	}
	want := "file:///Users/a%20b/Library/x.db?" + q.Encode()
	if got := dsn("/Users/a b/Library/x.db"); got != want {
		t.Errorf("dsn = %q, want %q", got, want)
	}
}

func TestOpenAppliesPragmas(t *testing.T) {
	path := testDBPath(t)
	s := openTestStore(t, path)

	for pragma, want := range map[string]string{
		"journal_mode": "wal",
		"foreign_keys": "1",
		"busy_timeout": "5000",
		"synchronous":  "1",
	} {
		var got string
		if err := s.db.QueryRow(`PRAGMA ` + pragma).Scan(&got); err != nil {
			t.Fatalf("PRAGMA %s: %v", pragma, err)
		}
		if got != want {
			t.Errorf("PRAGMA %s = %q, want %q", pragma, got, want)
		}
	}
	// WAL 模式的伴生文件在连接存续期间存在。
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); err != nil {
			t.Errorf("伴生文件 %s 不存在: %v", suffix, err)
		}
	}
}

func TestOpenCreatesParentDirs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "state-maestro.db")
	openTestStore(t, path)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("数据库文件未创建: %v", err)
	}
}

func TestUniqueConstraintsEnforcedByDB(t *testing.T) {
	s := newTestStore(t)

	// 部分唯一索引 idx_tasks_active：同一 (project, worktree) 的第二个非终态任务被库层拒绝。
	if err := rawInsertTask(t, s, "t-1", "shop", "wt", "CODING"); err != nil {
		t.Fatalf("首行插入失败: %v", err)
	}
	err := rawInsertTask(t, s, "t-2", "shop", "wt", "CREATED")
	if !strings.Contains(err.Error(), "UNIQUE constraint failed: tasks.project, tasks.worktree") {
		t.Fatalf("第二个活跃任务的错误 = %v, want idx_tasks_active 唯一约束冲突", err)
	}
	// 换 project 或换 worktree 不受限；终态之间、终态与活跃任务之间互不排斥。
	for _, row := range [][4]string{
		{"t-3", "blog", "wt", "CODING"},
		{"t-4", "shop", "wt-2", "CREATED"},
		{"t-5", "shop", "wt", "DONE"},
		{"t-6", "shop", "wt", "ABORTED"},
	} {
		if err := rawInsertTask(t, s, row[0], row[1], row[2], row[3]); err != nil {
			t.Errorf("插入 %v 失败: %v", row, err)
		}
	}
	// 主键：task_id 重复被库层拒绝。
	err = rawInsertTask(t, s, "t-1", "blog", "wt-x", "DONE")
	if !strings.Contains(err.Error(), "UNIQUE constraint failed: tasks.task_id") {
		t.Errorf("重复 task_id 的错误 = %v, want tasks.task_id 唯一约束冲突", err)
	}
}

// 库里的行若被外部工具写坏（JSON 非法），读取应返回错误而不是 panic。
func TestCorruptRowsReturnErrors(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.db.Exec(`INSERT INTO tasks (`+taskColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"t-bad", "shop", "wt", "/repo/wt", "CREATED", "{", "{", "{", "t", "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(testCtx, "t-bad"); err == nil {
		t.Error("guards 非法时 Get 未报错")
	}
	if _, err := s.db.Exec(`UPDATE tasks SET guards = '{}' WHERE task_id = 't-bad'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(testCtx, "t-bad"); err == nil {
		t.Error("evidence 非法时 Get 未报错")
	}
	if _, err := s.List(testCtx, Filter{Limit: 10}); err == nil {
		t.Error("metadata 非法时 List 未报错")
	}
}

func TestForeignKeysEnforcedByDB(t *testing.T) {
	s := newTestStore(t)
	_, err := s.db.Exec(`INSERT INTO transitions
	 (task_id, seq, from_state, event, to_state, actor, summary, created_at)
	 VALUES ('nope', 1, 'CREATED', 'START_DESIGN', 'DESIGNING', 'leader', 'x', '2026-12-07T10:00:00.000Z')`)
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Errorf("给不存在的任务写轨迹的错误 = %v, want FOREIGN KEY 约束失败", err)
	}
}

func TestReopenPreservesData(t *testing.T) {
	path := testDBPath(t)
	s := openTestStore(t, path)
	s.now = tickClock(epoch)
	task := mustCreate(t, s, "shop", "wt")
	want := fire(t, s, task.TaskID, fsm.EventStartDesign, "开始设计")
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 再次 Open 是幂等的：建表语句可重复执行，数据原样保留。
	s2 := openTestStore(t, path)
	got, err := s2.Get(testCtx, task.TaskID)
	if err != nil {
		t.Fatalf("重开后 Get: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("重开后快照 = %+v, want %+v", got, want)
	}
	traj, err := s2.Trajectory(testCtx, task.TaskID, Page{Limit: 20})
	if err != nil || traj.Total != 1 {
		t.Errorf("重开后轨迹 = (%+v, %v), want 1 条", traj, err)
	}
	if _, err := s2.Create(testCtx, CreateInput{Project: "shop", Worktree: "wt", WorktreePath: "/repo/wt"}); err == nil {
		t.Error("重开后活跃任务唯一性失效")
	} else {
		assertCode(t, err, CodeActiveTaskExists)
	}
}

func TestIntegrityAfterWorkflow(t *testing.T) {
	s := newTestStore(t)
	task := mustCreate(t, s, "shop", "wt")
	drive(t, s, task.TaskID, fsm.StateDone)

	var check string
	if err := s.db.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Errorf("integrity_check = (%q, %v), want ok", check, err)
	}
	var violations int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil || violations != 0 {
		t.Errorf("外键违例 = (%d, %v), want 0", violations, err)
	}
}

// TestWriteWaitsForOtherConnection 验证跨连接（等价于跨进程）写锁竞争时，
// 后到的事务会等待 busy_timeout 而不是立即失败。
func TestWriteWaitsForOtherConnection(t *testing.T) {
	path := testDBPath(t)
	a := openTestStore(t, path)
	b := openTestStore(t, path)
	task := mustCreate(t, a, "shop", "wt")

	tx, err := a.db.BeginTx(testCtx, nil) // BEGIN IMMEDIATE：连接 a 持有写锁
	if err != nil {
		t.Fatalf("开启事务: %v", err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		tx.Commit()
	}()

	start := time.Now()
	got := fire(t, b, task.TaskID, fsm.EventStartDesign, "等待后写入")
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond {
		t.Errorf("连接 b 未等待写锁就完成了写入（耗时 %v）", elapsed)
	}
	if got.State != fsm.StateDesigning {
		t.Errorf("state = %s, want DESIGNING", got.State)
	}
}

func TestDBBusyIsReportedAsRetryable(t *testing.T) {
	path := testDBPath(t)
	openTestStore(t, path) // 先建好表

	// busy_timeout 设为 1ms，使锁竞争快速失败。
	u, err := url.Parse(dsn(path))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	var pragmas []string
	for _, p := range q["_pragma"] {
		if !strings.HasPrefix(p, "busy_timeout") {
			pragmas = append(pragmas, p)
		}
	}
	q["_pragma"] = append([]string{"busy_timeout(1)"}, pragmas...)
	u.RawQuery = q.Encode()

	open := func() *sql.DB {
		db, err := sql.Open("sqlite", u.String())
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { db.Close() })
		return db
	}
	a, b := open(), open()

	tx, err := a.BeginTx(testCtx, nil)
	if err != nil {
		t.Fatalf("连接 a 开启事务: %v", err)
	}
	defer tx.Rollback()
	_, err = b.BeginTx(testCtx, nil)
	assertCode(t, dbError("开启迁移事务", err), CodeBusy)

	// 非锁冲突的错误不被误翻译成 DB_BUSY。
	_, queryErr := b.Exec(`SELECT * FROM no_such_table`)
	if got := dbError("查询", queryErr); got == nil || strings.Contains(got.Error(), CodeBusy) {
		t.Errorf("普通 SQL 错误被误翻译为 DB_BUSY: %v", got)
	}
}

func TestConcurrentTransitionsSerialize(t *testing.T) {
	// 两个 Store 实例共用同一文件，模拟多进程访问下的并发迁移。
	path := testDBPath(t)
	a := openTestStore(t, path)
	b := openTestStore(t, path)
	task := mustCreate(t, a, "shop", "wt")

	const n = 32
	var start sync.WaitGroup
	start.Add(1)
	errs := make(chan error, n)
	for i := range n {
		s := a
		if i%2 == 1 {
			s = b
		}
		go func() {
			start.Wait()
			_, _, err := s.Transition(testCtx, task.TaskID, TransitionInput{
				Step: fsm.Step{Event: fsm.EventStartDesign, Summary: "并发"},
			})
			errs <- err
		}()
	}
	start.Done()

	var ok int
	for range n {
		err := <-errs
		if err == nil {
			ok++
			continue
		}
		assertCode(t, err, fsm.CodeIllegalTransition)
	}
	if ok != 1 {
		t.Errorf("成功的迁移数 = %d, want 1", ok)
	}
	got, err := a.Get(testCtx, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != fsm.StateDesigning {
		t.Errorf("state = %s, want DESIGNING", got.State)
	}
	if n := countRows(t, a, "transitions", task.TaskID); n != 1 {
		t.Errorf("轨迹行数 = %d, want 1", n)
	}
}
