package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"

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

func syncNews(ctx context.Context, c config.Config, log *logging.Logger, codes string, workers, limit int, refreshMeta bool) error {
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
