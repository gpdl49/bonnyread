package housekeeping

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Result reports how much work a housekeeper removed.
type Result struct {
	Deleted int
}

// Func runs one retention or maintenance pass.
type Func func(ctx context.Context) (Result, error)

// Task is a registered housekeeper (PLT-107).
type Task struct {
	Name    string
	Timeout time.Duration
	Run     Func
}

// Registry holds housekeepers registered before the queue starts.
type Registry struct {
	mu     sync.Mutex
	tasks  []Task
	byName map[string]Task
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{byName: make(map[string]Task)}
}

// Register adds a housekeeper. Duplicate names fail.
func (reg *Registry) Register(task Task) error {
	if task.Name == "" {
		return fmt.Errorf("housekeeper name is required")
	}
	if task.Run == nil {
		return fmt.Errorf("housekeeper %q has no run function", task.Name)
	}
	if task.Timeout <= 0 {
		task.Timeout = 5 * time.Minute
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if _, exists := reg.byName[task.Name]; exists {
		return fmt.Errorf("duplicate housekeeper %q", task.Name)
	}
	reg.byName[task.Name] = task
	reg.tasks = append(reg.tasks, task)
	return nil
}

// Tasks returns registered housekeepers in registration order.
func (reg *Registry) Tasks() []Task {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	out := make([]Task, len(reg.tasks))
	copy(out, reg.tasks)
	return out
}

// Lookup returns one housekeeper by name.
func (reg *Registry) Lookup(name string) (Task, bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	task, ok := reg.byName[name]
	return task, ok
}
