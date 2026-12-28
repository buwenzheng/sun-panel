package global

import (
	"sun-panel/lib/queue"
	"sun-panel/lib/queue/queueMemory"
)

// 创建一个队列
// name:缓存名称
func NewQueuer(name string) queue.Queuer {
	return queueMemory.New()
}
