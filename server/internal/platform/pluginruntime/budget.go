package pluginruntime

import (
	"sync"
	"time"
)

// scriptBudget 只给脚本自己运行的时间计时：进入宿主函数时 pause，离开时 resume。
// 创建即开始计时；到期时在锁内标记，再在锁外调用 onExpire。
type scriptBudget struct {
	mu        sync.Mutex
	remaining time.Duration
	started   time.Time
	timer     *time.Timer
	gen       int // 每次 resume 或 stop 递增，旧计时器触发时据此识别并忽略
	running   bool
	expired   bool
	stopped   bool
	onExpire  func()
}

func newScriptBudget(limit time.Duration, onExpire func()) *scriptBudget {
	b := &scriptBudget{remaining: limit, onExpire: onExpire}
	b.resume()
	return b
}

// resume 按剩余时间重新计时；已到期或已停止后不再计时。
func (b *scriptBudget) resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running || b.expired || b.stopped {
		return
	}
	b.running = true
	b.started = time.Now()
	b.gen++
	gen := b.gen
	b.timer = time.AfterFunc(max(b.remaining, 0), func() { b.fire(gen) })
}

// pause 停表并扣除这一段已用的时间。
func (b *scriptBudget) pause() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.running {
		return
	}
	b.running = false
	b.gen++
	b.timer.Stop()
	b.remaining -= time.Since(b.started)
}

// stop 结束计时，报告预算是否已经到期。
func (b *scriptBudget) stop() (expired bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	b.running = false
	b.gen++
	if b.timer != nil {
		b.timer.Stop()
	}
	return b.expired
}

func (b *scriptBudget) fire(gen int) {
	b.mu.Lock()
	if gen != b.gen || !b.running {
		b.mu.Unlock()
		return
	}
	b.running = false
	b.expired = true
	b.mu.Unlock()
	b.onExpire()
}
