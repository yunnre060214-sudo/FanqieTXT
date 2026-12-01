package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const maxCachedChapter = 16 << 20

type chapterCache struct {
	root *os.Root
}

func openCache(path string) (chapterCache, error) {
	if err := ensurePrivateDirs(path); err != nil {
		return chapterCache{}, err
	}
	root, err := os.OpenRoot(path)
	return chapterCache{root: root}, err
}

func ensurePrivateDirs(path string) error {
	for _, dir := range []string{filepath.Dir(path), path} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return errors.New("数据目录应为仅当前用户可访问的真实目录")
		}
	}
	return nil
}

func chapterFile(id string, fromChrome bool) string {
	if fromChrome {
		return id + "-chrome.txt"
	}
	return id + ".txt"
}

func validCacheInfo(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= maxCachedChapter
}

func (c chapterCache) readable(name string) bool {
	info, err := c.root.Lstat(name)
	return err == nil && validCacheInfo(info)
}

func (c chapterCache) open(name string) (*os.File, error) {
	if !c.readable(name) {
		return nil, fs.ErrNotExist
	}
	file, err := c.root.Open(name)
	if err != nil {
		return nil, err
	}
	if info, err := file.Stat(); err != nil || !validCacheInfo(info) {
		file.Close()
		return nil, fs.ErrInvalid
	}
	return file, nil
}

func (c chapterCache) save(name, body string) error {
	if len(body) == 0 || len(body) > maxCachedChapter {
		return fs.ErrInvalid
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	temp := "chapter-" + hex.EncodeToString(random[:]) + ".tmp"
	file, err := c.root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer c.root.Remove(temp)
	_, writeErr := io.WriteString(file, body)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return c.root.Rename(temp, name)
}
