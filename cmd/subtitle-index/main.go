// subtitle-index transforms supplied cloud listings into MSG subtitle indices.
// It has no network client and does not read or write the production cache.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/ShukeBta/MediaStationGo/internal/model"
	"github.com/ShukeBta/MediaStationGo/internal/service"
)

var version = "dev"

func run() error {
	mode := flag.String("mode", "build", "plan or build")
	showVersion := flag.Bool("version", false, "print immutable build version")
	flag.Parse()
	if *showVersion {
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"version": version})
	}
	if *mode != "plan" && *mode != "build" {
		return errors.New("mode must be plan or build")
	}
	var input struct {
		Media       []model.Media                           `json:"media"`
		Directories []service.CloudSubtitleDirectoryEntries `json:"directories"`
	}
	body, err := io.ReadAll(io.LimitReader(os.Stdin, (16<<20)+1))
	if err != nil {
		return err
	}
	if len(body) > 16<<20 {
		return errors.New("index input exceeds 16 MiB")
	}
	if err := json.Unmarshal(body, &input); err != nil {
		return err
	}
	if *mode == "plan" {
		directories, err := service.CloudSubtitleIndexDirectories(input.Media, input.Directories)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"directories": directories})
	}
	indices, err := service.BuildCloudSubtitleIndices(context.Background(), input.Media, input.Directories)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"indices": indices})
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
