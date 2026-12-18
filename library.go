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
)

type savedProfile struct {
	Name   string
	Path   string
	Source string
	Script string
}

type profileLibrary struct {
	Profiles []savedProfile
	Selected int
}

func libraryPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "Stillwind", "profile-library.json"), nil
}

func readLibrary() (profileLibrary, error) {
	var library profileLibrary
	path, err := libraryPath()
	if err != nil {
		return library, err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return library, nil
	}
	if err != nil {
		return library, err
	}
	defer file.Close()
	err = json.NewDecoder(io.LimitReader(file, 8<<20)).Decode(&library)
	if err == nil && (library.Selected < 0 || (len(library.Profiles) > 0 && library.Selected >= len(library.Profiles))) {
		err = errors.New("配置库的当前配置索引无效")
	}
	return library, err
}

func (library profileLibrary) save() error {
	path, err := libraryPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".profile-library-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(library)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (library profileLibrary) current() string {
	if len(library.Profiles) == 0 {
		return ""
	}
	return library.Profiles[library.Selected].Path
}

func (library profileLibrary) summary() string {
	var text strings.Builder
	for index, profile := range library.Profiles {
		marker := " "
		if index == library.Selected {
			marker = "•"
		}
		fmt.Fprintf(&text, "%s %d. %s\n", marker, index+1, profile.Name)
	}
	return strings.TrimSpace(text.String())
}

func (library *profileLibrary) selectNumber(number string) error {
	index, err := strconv.Atoi(strings.TrimSpace(number))
	if err != nil || index < 1 || index > len(library.Profiles) {
		return errors.New("请输入列表中的配置编号")
	}
	library.Selected = index - 1
	return nil
}

func (library *profileLibrary) add(ctx context.Context, source, script, name string) error {
	path, err := importProfile(ctx, source, script)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filepath.Base(path)
	}
	library.Profiles = append(library.Profiles, savedProfile{
		Name: name, Path: path, Source: source, Script: script,
	})
	library.Selected = len(library.Profiles) - 1
	return nil
}
