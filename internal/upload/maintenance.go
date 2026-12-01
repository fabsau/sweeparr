package upload

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/fabsau/sweeparr/internal/config"
)

func (c *Client) Replicate(ctx context.Context, task config.UploadMaintenance, target config.UploadRemote, group string) (Job, error) {
	method := "sync/copy"
	options := map[string]any{"CheckSum": true, "DryRun": task.DryRun}
	if task.Mirror {
		var source struct {
			Item *struct {
				IsDir bool `json:"IsDir"`
			} `json:"item"`
		}
		if err := c.call(ctx, "operations/stat", map[string]any{"fs": task.Source.Remote + ":", "remote": task.Source.Prefix}, &source); err != nil {
			return Job{}, err
		}
		if source.Item == nil || !source.Item.IsDir {
			return Job{}, errors.New("mirror source directory is unavailable")
		}
		method = "sync/sync"
		options["MaxDelete"] = task.MaxDeletes
	}
	var job Job
	err := c.call(ctx, method, map[string]any{
		"srcFs": task.Source.String(), "dstFs": target.String(),
		"_async": true, "_group": group, "_config": options,
	}, &job)
	if err != nil {
		return Job{}, err
	}
	if job.ID < 1 {
		return Job{}, errors.New("rclone returned an invalid replication job ID")
	}
	return job, nil
}

func (c *Client) DeleteWhiteout(ctx context.Context, target config.UploadRemote, filename string, remaining int, allowTrees bool) (int, error) {
	params := map[string]any{"fs": target.String(), "remote": filename}
	var response struct {
		Item *struct {
			IsDir bool `json:"IsDir"`
		} `json:"item"`
	}
	if err := c.call(ctx, "operations/stat", params, &response); err != nil {
		return 0, err
	}
	if response.Item == nil {
		return 0, nil
	}
	if !response.Item.IsDir {
		if remaining < 1 {
			return 0, errors.New("whiteout deletion limit reached")
		}
		return 1, c.call(ctx, "operations/deletefile", params, nil)
	}
	if !allowTrees {
		return 0, errors.New("whiteout refers to a remote directory")
	}
	var listing struct {
		List []struct {
			Path string `json:"Path"`
		} `json:"list"`
	}
	subtree := config.UploadRemote{Remote: target.Remote, Prefix: path.Join(target.Prefix, filename)}
	listParams := map[string]any{"fs": subtree.String(), "remote": "", "opt": map[string]bool{"recurse": true, "filesOnly": true}}
	if err := c.call(ctx, "operations/list", listParams, &listing); err != nil {
		return 0, err
	}
	if len(listing.List) > remaining {
		return 0, errors.New("remote directory exceeds the whiteout file deletion limit")
	}
	files := make([]string, 0, len(listing.List))
	for _, item := range listing.List {
		child := path.Clean(item.Path)
		if child == "." || child == ".." || strings.HasPrefix(child, "../") ||
			path.IsAbs(child) || strings.ContainsAny(child, `:\`) || config.HasControlChars(child) {
			return 0, errors.New("rclone returned a path outside the whiteout directory")
		}
		files = append(files, path.Join(filename, child))
	}
	for i, file := range files {
		if err := c.call(ctx, "operations/deletefile", map[string]any{"fs": target.String(), "remote": file}, nil); err != nil {
			return i, err
		}
	}
	err := c.call(ctx, "operations/rmdirs", map[string]any{"fs": target.String(), "remote": filename, "leaveRoot": false}, nil)
	return len(files), err
}
