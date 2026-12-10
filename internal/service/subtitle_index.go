package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ShukeBta/MediaStationGo/internal/model"
	"github.com/ShukeBta/MediaStationGo/internal/service/cloud"
)

// CloudSubtitleDirectoryRef identifies a directory required by subtitle discovery.
type CloudSubtitleDirectoryRef struct {
	Provider string `json:"provider"`
	Ref      string `json:"ref"`
}

// CloudSubtitleDirectoryEntries contains a directory response from the configured provider.
type CloudSubtitleDirectoryEntries struct {
	CloudSubtitleDirectoryRef
	Entries []cloud.FileEntry `json:"entries"`
}

func subtitleIndexListings(media []model.Media, listings []CloudSubtitleDirectoryEntries) (map[cloudSubtitleDirectory][]cloud.FileEntry, error) {
	if len(media) == 0 {
		return nil, errors.New("explicit media rows are required")
	}
	ids := make(map[string]bool, len(media))
	for _, item := range media {
		if !safeSubtitleMediaID(item.ID) || ids[item.ID] {
			return nil, errors.New("invalid or duplicate media id")
		}
		if _, _, ok := cloudSubtitleMediaRef(item); !ok {
			return nil, fmt.Errorf("media %s has no cloud directory reference", item.ID)
		}
		ids[item.ID] = true
	}
	directories := make(map[cloudSubtitleDirectory][]cloud.FileEntry, len(listings))
	for _, listing := range listings {
		key := cloudSubtitleDirectory{provider: listing.Provider, ref: listing.Ref}
		if strings.TrimSpace(key.provider) == "" || strings.TrimSpace(key.ref) == "" || listing.Entries == nil {
			return nil, errors.New("invalid cloud directory listing")
		}
		if _, exists := directories[key]; exists {
			return nil, errors.New("duplicate cloud directory listing")
		}
		directories[key] = listing.Entries
	}
	return directories, nil
}

// CloudSubtitleIndexDirectories plans the same parent and subtitle directories
// used by ingestion. It reads only the supplied media and directory metadata.
func CloudSubtitleIndexDirectories(media []model.Media, listings []CloudSubtitleDirectoryEntries) ([]CloudSubtitleDirectoryRef, error) {
	directories, err := subtitleIndexListings(media, listings)
	if err != nil {
		return nil, err
	}
	required := make(map[cloudSubtitleDirectory]bool)
	for _, item := range media {
		provider, ref, _ := cloudSubtitleMediaRef(item)
		parent, name := splitCloudRef(ref)
		if parent == "" || name == "" {
			return nil, fmt.Errorf("media %s has an invalid cloud directory reference", item.ID)
		}
		key := cloudSubtitleDirectory{provider: provider, ref: parent}
		required[key] = true
		for _, entry := range directories[key] {
			if entry.IsDir && isSubtitleDirectory(entry.Name) && strings.TrimSpace(entry.ID) != "" {
				required[cloudSubtitleDirectory{provider: provider, ref: entry.ID}] = true
			}
		}
	}
	result := make([]CloudSubtitleDirectoryRef, 0, len(required))
	for key := range required {
		result = append(result, CloudSubtitleDirectoryRef{Provider: key.provider, Ref: key.ref})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Provider != result[j].Provider {
			return result[i].Provider < result[j].Provider
		}
		return result[i].Ref < result[j].Ref
	})
	return result, nil
}

// BuildCloudSubtitleIndices builds the existing tracks.json format without
// downloading subtitle contents or writing files. Missing listings are errors.
func BuildCloudSubtitleIndices(ctx context.Context, media []model.Media, listings []CloudSubtitleDirectoryEntries) ([]materializedSubtitleIndex, error) {
	directories, err := subtitleIndexListings(media, listings)
	if err != nil {
		return nil, err
	}
	result := make([]materializedSubtitleIndex, 0, len(media))
	for _, item := range media {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tracks, err := loadCloudSubtitleTracks(ctx, item, func(_ context.Context, provider, ref string) ([]cloud.FileEntry, error) {
			entries, exists := directories[cloudSubtitleDirectory{provider: provider, ref: ref}]
			if !exists {
				return nil, errors.New("required cloud directory listing was not supplied")
			}
			return entries, nil
		})
		if err != nil {
			return nil, err
		}
		index, err := cloudSubtitleIndexFromTracks(item, tracks)
		if err != nil {
			return nil, err
		}
		if len(index.Tracks) == 0 {
			index.CachedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
		result = append(result, index)
	}
	return result, nil
}

func cloudSubtitleIndexFromTracks(media model.Media, tracks []SubtitleTrack) (materializedSubtitleIndex, error) {
	provider, _, ok := cloudSubtitleMediaRef(media)
	if !ok {
		return materializedSubtitleIndex{}, errors.New("media has no cloud directory reference")
	}
	tracks = uniqueCloudSubtitleTracks(tracks)
	if len(tracks) > maxMaterializedCloudSubtitleTracks {
		return materializedSubtitleIndex{}, fmt.Errorf("cloud subtitle count %d exceeds limit %d", len(tracks), maxMaterializedCloudSubtitleTracks)
	}
	index := materializedSubtitleIndex{MediaID: media.ID, Provider: provider, MediaPath: media.Path, Tracks: make([]materializedSubtitleIndexTrack, 0, len(tracks))}
	for _, track := range tracks {
		typ, ref, name, ok := parseCloudSubtitlePath(track.Path)
		if !ok || !strings.EqualFold(typ, provider) {
			return materializedSubtitleIndex{}, errors.New("invalid cloud subtitle path")
		}
		ext, ok := normalizeSubtitleExtension(filepath.Ext(firstNonEmpty(name, ref)))
		if !ok {
			return materializedSubtitleIndex{}, fmt.Errorf("unsupported cloud subtitle format %q", name)
		}
		filename := materializedCloudSubtitleFilename(track.Path, ext)
		index.Tracks = append(index.Tracks, materializedSubtitleIndexTrack{Filename: filename, Name: firstNonEmpty(strings.TrimSpace(track.Name), filename), Lang: track.Lang, Label: track.Label, SourcePath: track.Path})
	}
	return index, nil
}
