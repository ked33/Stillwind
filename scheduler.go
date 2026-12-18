package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
)

type scheduledTask struct {
	Path string
	Expression string
	Disabled bool
}

type taskScheduler struct {
	mu sync.Mutex
	tasks []scheduledTask
	entries []cron.EntryID
	engine *cron.Cron
	last string
	cancel context.CancelFunc
	closed bool
}

func taskFile() (string,error) {
	path, err := libraryPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "scheduled-tasks.json"), nil
}

func (scheduler *taskScheduler) initLocked() error {
	if scheduler.closed {
		return errors.New("计划任务正在关闭")
	}
	if scheduler.engine != nil {
		return nil
	}
	path, err := taskFile()
	if err != nil {
		return err
	}
	file, err := os.Open(path)
	var tasks []scheduledTask
	if err == nil {
		err = json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&tasks)
		file.Close()
		if err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(tasks) > 100 {
		return errors.New("计划任务超过 100 条")
	}
	engine := cron.New(cron.WithSeconds())
	ctx, cancel := context.WithCancel(context.Background())
	entries, err := scheduler.install(engine, ctx, tasks)
	if err != nil {
		cancel()
		return err
	}
	scheduler.tasks, scheduler.entries = tasks, entries
	scheduler.engine, scheduler.cancel = engine, cancel
	engine.Start()
	return nil
}

func (scheduler *taskScheduler) install(engine *cron.Cron, ctx context.Context, tasks []scheduledTask) ([]cron.EntryID, error) {
	entries := make([]cron.EntryID, len(tasks))
	for i, task := range tasks {
		if task.Disabled {
			continue
		}
		job := cron.FuncJob(func() {
			if !scheduler.mu.TryLock() {
				return
			}
			defer scheduler.mu.Unlock()
			if ctx.Err() != nil {
				return
			}
			start := time.Now()
			message, err := runTaskScript(ctx, task.Path)
			if err != nil {
				message = err.Error()
			}
			scheduler.last = fmt.Sprintf("%s · %s · %s · %s", start.Format(time.DateTime), filepath.Base(task.Path), time.Since(start).Round(time.Millisecond), message)
		})
		id, err := engine.AddJob(task.Expression, job)
		if err != nil {
			return nil, err
		}
		entries[i] = id
	}
	return entries, nil
}

func (scheduler *taskScheduler) change(edit func([]scheduledTask) ([]scheduledTask, error)) (string, error) {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	if err := scheduler.initLocked(); err != nil {
		return "", err
	}
	if edit != nil {
		tasks, err := edit(append([]scheduledTask(nil), scheduler.tasks...))
		if err != nil {
			return "", err
		}
		if err := scheduler.replaceLocked(tasks); err != nil {
			return "", err
		}
	}
	var result strings.Builder
	for i, task := range scheduler.tasks {
		next := "已停用"
		if !task.Disabled {
			entry := scheduler.engine.Entry(scheduler.entries[i])
			if entry.Next.IsZero() {
				next = "尚无下次运行时间"
			} else {
				next = entry.Next.Format(time.DateTime)
			}
		}
		fmt.Fprintf(&result, "%d. %s · %s · %s\n", i+1, filepath.Base(task.Path), task.Expression, next)
	}
	if scheduler.last != "" {
		fmt.Fprintf(&result, "最近运行 · %s", scheduler.last)
	}
	if result.Len() == 0 {
		return "暂无计划任务", nil
	}
	return strings.TrimSpace(result.String()), nil
}

func (scheduler *taskScheduler) replaceLocked(tasks []scheduledTask) error {
	engine := cron.New(cron.WithSeconds())
	ctx, cancel := context.WithCancel(context.Background())
	entries, err := scheduler.install(engine, ctx, tasks)
	if err != nil {
		cancel()
		return err
	}
	path, err := taskFile()
	if err == nil {
		err = writeJSON(path, tasks)
	}
	if err != nil {
		cancel()
		return err
	}
	scheduler.cancel()
	scheduler.engine.Stop()
	scheduler.tasks, scheduler.entries = tasks, entries
	scheduler.engine, scheduler.cancel = engine, cancel
	engine.Start()
	return nil
}

func (scheduler *taskScheduler) close() {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	scheduler.closed = true
	if scheduler.engine != nil {
		scheduler.cancel()
		scheduler.engine.Stop()
	}
}

func appendTask(tasks []scheduledTask, path, expression string) ([]scheduledTask, error) {
	path, expression = strings.TrimSpace(path), strings.TrimSpace(expression)
	if len(tasks) >= 100 {
		return nil, errors.New("计划任务已达 100 条")
	}
	if !filepath.IsAbs(path) {
		return nil, errors.New("请输入任务脚本的绝对路径")
	}
	if len(strings.Fields(expression)) != 6 {
		return nil, errors.New("请输入六段 Cron 表达式")
	}
	return append(tasks, scheduledTask{Path: path, Expression: expression}), nil
}

func changeTaskNumber(tasks []scheduledTask, number string, remove bool) ([]scheduledTask, error) {
	index, err := strconv.Atoi(strings.TrimSpace(number))
	if err != nil || index < 1 || index > len(tasks) {
		return nil, errors.New("请输入列表中的计划任务编号")
	}
	index--
	if remove {
		return append(tasks[:index], tasks[index+1:]...), nil
	}
	tasks[index].Disabled = !tasks[index].Disabled
	return tasks, nil
}
