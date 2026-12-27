package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
)

const defaultThreads = 4

type hydraria struct {
	base    string
	threads int
}

// The launcher owns this instance. Never follow control requests off loopback.
var control = &http.Client{
	Timeout:       2 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var taskID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func (h hydraria) create(ctx context.Context, localSource string) (string, error) {
	// The v0.2.0 release requires volumes; `url` only works on newer builds.
	body, err := json.Marshal(map[string]any{
		"volumes": [][]string{{localSource}}, "max_per_volume": h.threads,
		"persist": false, "cache": false,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.base+"/api/tasks", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := control.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("create task: HTTP %d", resp.StatusCode)
	}
	var result struct {
		ID string `json:"task_id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result); err != nil || !taskID.MatchString(result.ID) {
		return "", errors.New("invalid task id")
	}
	return result.ID, nil
}

func (h hydraria) remove(id string) error {
	req, err := http.NewRequest(http.MethodDelete, h.base+"/api/tasks/"+id, nil)
	if err != nil {
		return err
	}
	resp, err := control.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("delete task: HTTP %d", resp.StatusCode)
	}
	return nil
}
