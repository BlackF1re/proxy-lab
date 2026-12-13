package save

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/BlackF1re/proxy-lab/check"
	"github.com/BlackF1re/proxy-lab/utils"
)

type RunStatus struct {
	State           string            `json:"state"`
	StartedAt       time.Time         `json:"startedAt"`
	FinishedAt      *time.Time        `json:"finishedAt,omitempty"`
	LastCompletedAt *time.Time        `json:"lastCompletedAt,omitempty"`
	LastNonemptyAt  *time.Time        `json:"lastNonemptyAt,omitempty"`
	Stats           *check.RoundStats `json:"stats,omitempty"`
	NodeCount       int               `json:"nodeCount"`
}

func runStatusPath() string {
	return filepath.Join(filepath.Dir(ResultsPath()), "run-status.json")
}

func ReadRunStatus() (RunStatus, error) {
	var run RunStatus
	data, err := os.ReadFile(runStatusPath())
	if err != nil {
		return run, err
	}
	err = json.Unmarshal(data, &run)
	return run, err
}

func BeginRun() RunStatus {
	previous, err := ReadRunStatus()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("Не удалось прочитать статус предыдущей проверки", "error", err)
	}
	run := RunStatus{
		State:           "running",
		StartedAt:       time.Now().UTC(),
		LastCompletedAt: previous.LastCompletedAt,
		LastNonemptyAt:  previous.LastNonemptyAt,
	}
	run.write()
	return run
}

func (run RunStatus) Finish(nodeCount int, err error) {
	finished := time.Now().UTC()
	run.FinishedAt = &finished
	run.NodeCount = nodeCount
	switch {
	case err != nil:
		run.State = "failed"
	case nodeCount == 0:
		run.State = "empty"
		run.LastCompletedAt = &finished
	default:
		run.State = "success"
		run.LastCompletedAt = &finished
		run.LastNonemptyAt = &finished
	}
	run.write()
}

func (run RunStatus) write() {
	data, err := json.Marshal(run)
	if err == nil {
		err = utils.WriteFileAtomic(runStatusPath(), data)
	}
	if err != nil {
		slog.Error("Не удалось записать статус проверки", "error", err)
	}
}
