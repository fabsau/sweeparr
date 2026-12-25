package upload

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

func (c *Client) Replicate(ctx context.Context, task config.UploadMaintenance, target config.UploadRemote, group string) (Job, error) {
	method := "sync/copy"
	options := safeCopyOptions(task.RcloneOptions, task.DryRun, false)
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
		// fs.DeleteModeAfter is 3 in the RC config; unlike CutoffMode this
		// field does not accept a string. Covered by the real RC contract.
		options["DeleteMode"] = 3
	}
	var job Job
	err := c.call(ctx, method, map[string]any{
		"srcFs": task.Source.String(), "dstFs": target.String(),
		"_async": true, "_group": group, "_config": options, "_filter": map[string]any{"ExcludeRule": task.Exclude, "DeleteExcluded": false},
	}, &job)
	if err != nil {
		return Job{}, err
	}
	if job.ID < 1 || job.ExecuteID == "" {
		return Job{}, errors.New("rclone returned an invalid replication job handle; use rclone 1.76 or newer")
	}
	return job, nil
}

func (c *Client) DeleteWhiteout(ctx context.Context, target config.UploadRemote, filename string, remaining int, allowTrees bool, beforeMutate ...func() error) (int, error) {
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
	for _, fn := range beforeMutate {
		if fn != nil {
			if err := fn(); err != nil {
				return 0, err
			}
		}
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
	listParams := map[string]any{"fs": subtree.String(), "remote": "", "opt": map[string]bool{"recurse": true, "filesOnly": true, "noMimeType": true, "noModTime": true}}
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

// MoveCandidates snapshots and validates a bounded file set before any remote
// mutation; individual movefile calls cannot expand into newly arriving files.
func (c *Client) MoveCandidates(ctx context.Context, task config.UploadMaintenance) ([]db.UploadMoveFile, error) {
	var listing struct {
		List []db.UploadMoveFile `json:"list"`
	}
	if err := c.call(ctx, "operations/list", map[string]any{"fs": task.Source.String(), "remote": "", "opt": map[string]bool{"recurse": true, "filesOnly": true, "noMimeType": true}, "_filter": map[string]any{"ExcludeRule": task.Exclude}}, &listing); err != nil {
		return nil, err
	}
	if len(listing.List) > task.MaxDeletes {
		return nil, errors.New("remote mover source exceeds its deletion limit")
	}
	result := make([]db.UploadMoveFile, 0, len(listing.List))
	for _, item := range listing.List {
		clean := path.Clean(item.Path)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) || strings.ContainsAny(clean, `:\`) || config.HasControlChars(clean) {
			return nil, errors.New("remote mover returned a path outside its source")
		}
		item.Path = clean
		result = append(result, item)
	}
	return result, nil
}

func (c *Client) MoveSourceUnchanged(ctx context.Context, source config.UploadRemote, expected db.UploadMoveFile) (bool, error) {
	var response struct {
		Item *db.UploadMoveFile `json:"item"`
	}
	err := c.call(ctx, "operations/stat", map[string]any{"fs": source.String(), "remote": expected.Path, "opt": map[string]bool{"filesOnly": true, "noMimeType": true}}, &response)
	if err != nil {
		return false, err
	}
	actual := response.Item
	return actual != nil && actual.Size == expected.Size && actual.ModTime == expected.ModTime && actual.ID == expected.ID, nil
}

func (c *Client) MoveFile(ctx context.Context, task config.UploadMaintenance, target config.UploadRemote, name, group string) (Job, error) {
	options := safeCopyOptions(task.RcloneOptions, task.DryRun, true)
	var job Job
	err := c.call(ctx, "operations/movefile", map[string]any{"srcFs": task.Source.String(), "srcRemote": name, "dstFs": target.String(), "dstRemote": name, "_config": options, "_async": true, "_group": group}, &job)
	if err == nil && (job.ID < 1 || job.ExecuteID == "") {
		return Job{}, errors.New("rclone returned an invalid mover job handle; use rclone 1.76 or newer")
	}
	return job, err
}
