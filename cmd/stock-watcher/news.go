package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/config"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/logging"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/news"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/storage"
)

func initNews(c config.Config) error {
	if err := storage.EnsureRoot(c.DataDir, c.RequireCIFS); err != nil {
		return err
	}
	db, err := storage.InitNews(c.DataDir, c.RequireCIFS)
	if err != nil {
		return err
	}
	defer db.Close()
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"status": "initialized", "news_db": db.Path(), "news_enabled": c.News.Enabled,
	})
}

func newsStatus(c config.Config) error {
	if !c.News.Enabled {
		return errors.New("news domain is disabled by configuration")
	}
	db, err := storage.OpenNewsView(c.DataDir, c.RequireCIFS)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("news database is not initialized; run stock-watcher init-news")
	}
	if err != nil {
		return err
	}
	defer db.Close()
	status, err := db.LoadStatus(context.Background())
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(status)
}

func checkNews(ctx context.Context, c config.Config) (any, error) {
	if !c.News.Enabled {
		return map[string]any{"enabled": false}, nil
	}
	db, err := storage.OpenNewsView(c.DataDir, c.RequireCIFS)
	if errors.Is(err, fs.ErrNotExist) {
		// The news domain runs independently from the market pipeline. A missing
		// news.db is an actionable hint, not a reason to fail the whole check.
		return map[string]any{
			"enabled":     true,
			"initialized": false,
			"status":      "not_initialized",
			"hint":        "run stock-watcher init-news",
		}, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return map[string]any{
			"enabled":     true,
			"initialized": false,
			"status":      "unavailable",
			"error":       "news database is unavailable",
		}, nil
	}
	defer db.Close()
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, err := db.LoadStatus(probeCtx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return map[string]any{
			"enabled":     true,
			"initialized": false,
			"status":      "unavailable",
			"error":       "news status is unreadable",
		}, nil
	}
	return map[string]any{
		"enabled":         true,
		"initialized":     true,
		"status":          "ready",
		"as_of":           status.AsOf,
		"stocks":          status.Stocks,
		"articles":        status.Articles,
		"signals":         status.Signals,
		"last_run_status": status.LastRun.Status,
		"last_synced_at":  status.LastSyncedAt,
	}, nil
}

func syncNews(ctx context.Context, c config.Config, log *logging.Logger, codes string, workers, limit int, refreshMeta, full bool) error {
	if !c.News.Enabled {
		return errors.New("news domain is disabled by configuration")
	}
	if limit < 0 {
		return errors.New("news-sync -limit must be zero or positive")
	}
	db, err := storage.OpenNews(c.DataDir, c.RequireCIFS)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("news database is not initialized; run stock-watcher init-news")
	}
	if err != nil {
		return err
	}
	defer db.Close()
	syncer := news.NewSyncer(c, db, log)
	defer syncer.Close()
	result, err := syncer.Run(ctx, news.SyncOptions{
		Codes:       parseAllMarketCodes(codes),
		Workers:     workers,
		RefreshMeta: refreshMeta,
		Limit:       limit,
		Full:        full,
	})
	if err != nil {
		return err
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		return err
	}
	if result.Status == "failed" {
		return errors.New("news synchronization failed for every requested stock")
	}
	return nil
}
