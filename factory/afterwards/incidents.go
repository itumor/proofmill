package afterwards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/router"
)

// alert is the part of an alert of Alertmanager that is shown. Its text is data from outside.
type alert struct {
	Labels struct {
		Name string `json:"alertname"`
	} `json:"labels"`
	StartsAt string `json:"startsAt"`
}

// incidents prints the alerts that fire now. It only reads: no record, no ticket, no message to anyone.
func incidents(ctx context.Context, e command.Env, args []string) error {
	if err := command.None(args); err != nil {
		return err
	}
	f := e.Config.Feature("incidents")
	if !f.On {
		fmt.Println("incidents is off, so no alert source was asked. features.incidents.on: true turns it on")
		return nil
	}
	source, _ := f.Settings["source"].(string)
	alerts, err := firing(ctx, source)
	if err != nil {
		fmt.Println("unknown: " + oneLine(router.Visible(err.Error())))
		return errors.New("the alert source gave no usable answer, so nobody knows whether an alert is firing")
	}
	if len(alerts) == 0 {
		fmt.Println("no alert is firing")
		return nil
	}
	var list strings.Builder
	for _, a := range alerts {
		fmt.Fprintln(&list, a)
	}
	fmt.Print(Fence(list.String()))
	return nil
}

// firing asks the source once. It follows no redirect, so that only the configured address is asked.
func firing(ctx context.Context, source string) ([]*alert, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, errors.New("features.incidents.source is no address that can be asked")
	}
	client := &http.Client{Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) { // without the address, whose query may hold a key
			err = u.Err
		}
		return nil, fmt.Errorf("the source does not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("the source answered with status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("the answer of the source broke off: %w", err)
	}
	var alerts []*alert
	if json.Unmarshal(body, &alerts) != nil || alerts == nil { // null is no list
		return nil, errors.New("the answer of the source is no JSON list of alerts")
	}
	for _, a := range alerts {
		if a == nil {
			return nil, errors.New("the list of the source holds an entry that is no alert")
		}
	}
	return alerts, nil
}

// String is one line: the time since which the alert fires, and its name.
func (a *alert) String() string {
	since := "unknown time"
	if t, err := time.Parse(time.RFC3339, a.StartsAt); err == nil && !t.IsZero() {
		since = t.UTC().Format(time.RFC3339)
	}
	name := oneLine(router.Visible(a.Labels.Name))
	if name == "" {
		name = "(alert without a name)"
	}
	return since + "  " + name
}
