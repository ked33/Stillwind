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
	RunPlugins           bool
	ID                   string
	Name                 string
	Notify               bool
	RefreshPlugins       bool
	SubscriptionSources  []string
	RuleSetNames         []string
	PluginFiles          []string
	Path                 string
	Expression           string
	Disabled             bool
	RefreshSubscriptions bool
	RefreshRuleSets      bool
	PluginFile           string
	PluginName           string
}

type taskScheduler struct {
	afterTask                func(string, bool)
	afterRuleSetsRefresh     func([]ruleSet)
	afterSubscriptionRefresh func()
	mu                       sync.Mutex
	running                  sync.Mutex
	historyMu                sync.Mutex
	tasks                    []scheduledTask
	entries                  []cron.EntryID
	engine                   *cron.Cron
	history                  []string
	cancel                   context.CancelFunc
	closed                   bool
}

func taskFile() (string, error) {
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
			if ctx.Err() != nil {
				return
			}
			scheduler.runTask(ctx, task)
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
		fmt.Fprintf(&result, "%d. %s · %s · %s\n", i+1, task.name(), task.Expression, next)
	}
	scheduler.historyMu.Lock()
	for i := len(scheduler.history) - 1; i >= 0; i-- {
		fmt.Fprintf(&result, "运行记录 · %s\n", scheduler.history[i])
	}
	scheduler.historyMu.Unlock()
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

func (scheduler *taskScheduler) reload() error {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	if scheduler.engine != nil {
		scheduler.cancel()
		scheduler.engine.Stop()
	}
	scheduler.engine, scheduler.cancel = nil, nil
	scheduler.tasks, scheduler.entries = nil, nil
	scheduler.closed = false
	return scheduler.initLocked()
}

var taskCronParser = cron.NewParser(cron.Second | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

func appendTask(tasks []scheduledTask, path, expression string, refresh bool) ([]scheduledTask, error) {
	path, expression = strings.TrimSpace(path), strings.TrimSpace(expression)
	if len(tasks) >= 100 {
		return nil, errors.New("计划任务已达 100 条")
	}
	if !refresh && !filepath.IsAbs(path) {
		return nil, errors.New("请输入任务脚本的绝对路径")
	}
	if err := validateTaskCron(expression); err != nil {
		return nil, err
	}
	return append(tasks, scheduledTask{Path: path, Expression: expression, RefreshSubscriptions: refresh}), nil
}

func changeTaskNumber(tasks []scheduledTask, number string, remove bool) ([]scheduledTask, error) {
	index, err := taskIndex(number, len(tasks))
	if err != nil {
		return nil, err
	}
	if remove {
		return append(tasks[:index], tasks[index+1:]...), nil
	}
	tasks[index].Disabled = !tasks[index].Disabled
	return tasks, nil
}

func taskIndex(number string, count int) (int, error) {
	index, err := strconv.Atoi(strings.TrimSpace(number))
	if err != nil || index < 1 || index > count {
		return 0, errors.New("请输入列表中的计划任务编号")
	}
	return index - 1, nil
}

func (scheduler *taskScheduler) runTask(ctx context.Context, task scheduledTask) (string, error) {
	if !scheduler.running.TryLock() {
		return "", errors.New("已有计划任务正在运行")
	}
	defer scheduler.running.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	start := time.Now()
	var message string
	var err error
	if len(task.SubscriptionSources) > 0 {
		message, err = refreshSelectedSubscriptions(ctx, task.SubscriptionSources)
		if err == nil && scheduler.afterSubscriptionRefresh != nil {
			scheduler.afterSubscriptionRefresh()
		}
	} else if len(task.RuleSetNames) > 0 {
		message, err = refreshSelectedRuleSets(ctx, task.RuleSetNames, scheduler.afterRuleSetsRefresh)
	} else if task.RunPlugins {
		message, err = runSelectedPlugins(ctx, task.PluginFiles)
	} else if task.RefreshPlugins || len(task.PluginFiles) > 0 {
		message, err = refreshSelectedPlugins(ctx, task.PluginFiles)
	} else if task.RefreshSubscriptions {
		batch, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		message, err = refreshSubscriptions(batch)
		if err == nil && scheduler.afterSubscriptionRefresh != nil {
			scheduler.afterSubscriptionRefresh()
		}
	} else if task.RefreshRuleSets {
		batch, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		message, err = refreshRuleSets(batch, scheduler.afterRuleSetsRefresh)
	} else if task.PluginFile != "" {
		message, err = runScheduledPlugin(ctx, task.PluginFile)
	} else {
		message, err = runTaskScript(ctx, task.Path)
	}
	result := message
	if err != nil {
		result = err.Error()
	}
	if scheduler.afterTask != nil {
		scheduler.afterTask(task.name()+" · "+result, task.Notify)
	}
	record := fmt.Sprintf("%s · %s · %s · %s", start.Format(time.DateTime), task.name(), time.Since(start).Round(time.Millisecond), result)
	scheduler.historyMu.Lock()
	defer scheduler.historyMu.Unlock()
	if len(scheduler.history) == 10 {
		copy(scheduler.history, scheduler.history[1:])
		scheduler.history[9] = record
	} else {
		scheduler.history = append(scheduler.history, record)
	}
	return message, err
}

func (scheduler *taskScheduler) runNumber(ctx context.Context, number string) (string, error) {
	task, err := scheduler.taskByNumber(number)
	if err != nil {
		return "", err
	}
	return scheduler.runTask(ctx, task)
}

func (scheduler *taskScheduler) taskByNumber(number string) (scheduledTask, error) {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	if err := scheduler.initLocked(); err != nil {
		return scheduledTask{}, err
	}
	index, err := taskIndex(number, len(scheduler.tasks))
	if err != nil {
		return scheduledTask{}, err
	}
	return scheduler.tasks[index], nil
}

func editTask(tasks []scheduledTask, number, path, expression string) ([]scheduledTask, error) {
	index, err := taskIndex(number, len(tasks))
	if err != nil {
		return nil, err
	}
	existing := tasks[index]
	if existing.PluginFile != "" || existing.RefreshRuleSets {
		expression = strings.TrimSpace(expression)
		if err := validateTaskCron(expression); err != nil {
			return nil, err
		}
		tasks[index].Expression = expression
		return tasks, nil
	}
	replacement, err := appendTask(nil, path, expression, existing.RefreshSubscriptions)
	if err != nil {
		return nil, err
	}
	replacement[0].Disabled = tasks[index].Disabled
	tasks[index] = replacement[0]
	return tasks, nil
}

func moveTask(tasks []scheduledTask, number string, delta int) ([]scheduledTask, error) {
	index, err := taskIndex(number, len(tasks))
	if err != nil {
		return nil, err
	}
	dest := index + delta
	if dest < 0 || dest >= len(tasks) {
		return nil, errors.New("任务已到列表边界")
	}
	tasks[index], tasks[dest] = tasks[dest], tasks[index]
	return tasks, nil
}

func (task scheduledTask) name() string {
	if task.RunPlugins && task.Name == "" {
		return "执行指定插件"
	}
	if task.Name != "" {
		return task.Name
	}
	if len(task.SubscriptionSources) > 0 {
		return "更新指定订阅"
	}
	if len(task.RuleSetNames) > 0 {
		return "更新指定规则集"
	}
	if task.RefreshPlugins || len(task.PluginFiles) > 0 {
		return "更新插件"
	}
	if task.PluginFile != "" {
		return task.PluginName
	}
	if task.RefreshSubscriptions {
		return "更新全部订阅"
	}
	if task.RefreshRuleSets {
		return "更新全部启用的规则集"
	}
	return filepath.Base(task.Path)
}

func validateTaskCron(expression string) error {
	if len(strings.Fields(expression)) != 6 {
		return errors.New("请输入六段 Cron 表达式")
	}
	if _, err := taskCronParser.Parse(expression); err != nil {
		return fmt.Errorf("Cron 表达式无效：%w", err)
	}
	return nil
}

func appendRuleRefreshTask(tasks []scheduledTask, expression string) ([]scheduledTask, error) {
	tasks, err := appendTask(tasks, "", expression, true)
	if err != nil {
		return nil, err
	}
	task := &tasks[len(tasks)-1]
	task.RefreshSubscriptions = false
	task.RefreshRuleSets = true
	return tasks, nil
}

func appendPluginTask(tasks []scheduledTask, number, expression string) ([]scheduledTask, error) {
	if len(tasks) >= 100 {
		return nil, errors.New("计划任务已达 100 条")
	}
	expression = strings.TrimSpace(expression)
	if err := validateTaskCron(expression); err != nil {
		return nil, err
	}
	store, err := openPluginLibrary()
	if err != nil {
		return nil, err
	}
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return nil, err
	}
	plugin := store.plugins[index]
	return append(tasks, scheduledTask{Expression: expression, PluginFile: plugin.File, PluginName: plugin.Name}), nil
}
