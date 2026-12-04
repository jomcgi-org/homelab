package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	parquet "github.com/parquet-go/parquet-go"
)

const sepaEndpoint = "https://timeseries.sepa.org.uk/KiWIS/KiWIS"

type gauge struct{ number, series string }

var gauges = []gauge{{"133171", "54076010"}, {"9514", "61557010"}}

type level struct {
	Timestamp int64   `parquet:"timestamp_unix_seconds"`
	Stage     float64 `parquet:"stage_metres"`
	Quality   int64   `parquet:"quality_code"`
}

func levels(body []byte, station gauge, day time.Time) ([]level, error) {
	var series []struct {
		ID      string `json:"ts_id"`
		Station string `json:"station_no"`
		Columns string
		Data    [][]json.RawMessage
	}
	if err := json.Unmarshal(body, &series); err != nil {
		return nil, err
	}
	if len(series) == 0 {
		return nil, nil
	}
	s := series[0]
	if len(series) != 1 || s.ID != station.series || s.Station != station.number || s.Columns != "Timestamp,Value,Quality Code" || len(s.Data) > 97 {
		return nil, errors.New("unexpected SEPA series")
	}
	rows := map[int64]level{}
	for _, cells := range s.Data {
		var t time.Time
		var stage *float64
		var quality *int64
		if len(cells) != 3 || json.Unmarshal(cells[0], &t) != nil || json.Unmarshal(cells[1], &stage) != nil || json.Unmarshal(cells[2], &quality) != nil {
			return nil, errors.New("invalid SEPA observation")
		}
		if t.Equal(day.Add(24*time.Hour)) || stage == nil {
			continue
		}
		if t.Before(day) || !t.Before(day.Add(24*time.Hour)) || !t.Equal(t.Truncate(15*time.Minute)) || quality == nil {
			return nil, errors.New("unexpected SEPA timestamp or quality")
		}
		row := level{t.Unix(), *stage, *quality}
		if old, ok := rows[row.Timestamp]; ok && old != row {
			return nil, errors.New("conflicting SEPA observations")
		}
		rows[row.Timestamp] = row
	}
	out := make([]level, 0, len(rows))
	for _, row := range rows {
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b level) int { return int(a.Timestamp - b.Timestamp) })
	return out, nil
}

func fetchLevels(client *http.Client, endpoint string, station gauge, day time.Time) ([]level, error) {
	q := url.Values{
		"service":         {"kisters"},
		"type":            {"queryServices"},
		"datasource":      {"0"},
		"format":          {"json"},
		"request":         {"getTimeseriesValues"},
		"ts_id":           {station.series},
		"from":            {day.Format(time.RFC3339)},
		"to":              {day.Add(24 * time.Hour).Format(time.RFC3339)},
		"timezone":        {"UTC"},
		"returnfields":    {"Timestamp,Value,Quality Code"},
		"metadata":        {"true"},
		"md_returnfields": {"station_no,ts_id"},
	}
	for attempt := 0; ; attempt++ {
		res, err := client.Get(endpoint + "?" + q.Encode())
		if err != nil {
			return nil, err
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			if attempt == 0 && res.StatusCode >= 500 && res.Header.Get("Retry-After") == "" {
				continue
			}
			return nil, fmt.Errorf("SEPA HTTP %d", res.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
		res.Body.Close()
		if err != nil {
			return nil, err
		}
		if len(body) > 1<<20 {
			return nil, errors.New("SEPA response exceeds 1 MiB")
		}
		return levels(body, station, day)
	}
}

type levelStore interface {
	Get(context.Context, string, string, string, int64) (r2.Object, error)
	PutParquet(context.Context, string, string, []byte) error
}

func archiveLevels(store levelStore, bucket string, client *http.Client, endpoint string, station gauge, day time.Time) error {
	ctx := context.Background()
	key := fmt.Sprintf("v1/date=%s/station=%s/levels.parquet", day.Format(time.DateOnly), station.number)
	_, err := store.Get(ctx, bucket, key, "", 1<<20)
	if err == nil {
		return nil
	}
	if !errors.Is(err, r2.ErrNotFound) {
		return err
	}
	rows, err := fetchLevels(client, endpoint, station, day)
	if err != nil || len(rows) == 0 {
		return err
	}
	var buf bytes.Buffer
	if err := parquet.Write(&buf, rows); err != nil {
		return err
	}
	return store.PutParquet(ctx, bucket, key, buf.Bytes())
}

func sepaDay(args []string, now time.Time) (time.Time, error) {
	today := now.UTC().Truncate(24 * time.Hour)
	switch len(args) {
	case 0:
		return today.AddDate(0, 0, -1), nil
	case 1:
		day, err := time.Parse(time.DateOnly, args[0])
		if err == nil && day.Before(today) {
			return day, nil
		}
	}
	return time.Time{}, errors.New("usage: sepa [YYYY-MM-DD] (one completed UTC day)")
}

func sepa(args []string) error {
	day, err := sepaDay(args, time.Now())
	if err != nil {
		return err
	}
	store, err := r2.New(os.Getenv("AWS_ENDPOINT_URL"), os.Getenv("AWS_REGION"), r2.Credentials{AccessKeyID: os.Getenv("AWS_ACCESS_KEY_ID"), SecretAccessKey: os.Getenv("AWS_SECRET_ACCESS_KEY")}, nil)
	if err != nil {
		return err
	}
	lock, err := os.Open("/var/lock/hikes")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return archiveDay(store, os.Getenv("BUCKET"), client, sepaEndpoint, day)
}

func archiveDay(store levelStore, bucket string, client *http.Client, endpoint string, day time.Time) error {
	var failures []error
	for _, station := range gauges {
		if err := archiveLevels(store, bucket, client, endpoint, station, day); err != nil {
			failures = append(failures, fmt.Errorf("%s station %s: %w", day.Format(time.DateOnly), station.number, err))
		}
	}
	return errors.Join(failures...)
}
