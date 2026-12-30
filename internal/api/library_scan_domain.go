package api

import (
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"
)

func ScanAcceptedToWire(value scanning.ScanAccepted) gen.LibraryScanAccepted {
	if value.JobId == "" {
		return gen.LibraryScanAccepted{}
	}
	state := gen.LibraryScanAcceptedQueued
	if value.Running {
		state = gen.LibraryScanAcceptedRunning
	}
	return gen.LibraryScanAccepted{JobId: value.JobId, RootId: value.RootId, Mode: gen.LibraryScanMode(value.Mode), State: state}
}

func ScanListToWire(values []scanning.ScanResource) gen.LibraryScanList {
	result := gen.LibraryScanList{Roots: make([]gen.LibraryScanResource, 0, len(values))}
	for _, value := range values {
		result.Roots = append(result.Roots, gen.LibraryScanResource{
			Counts: (*gen.LibraryScanCounts)(value.Counts), Error: value.Error, FinishedAt: value.FinishedAt,
			IntervalSeconds: value.IntervalSeconds, LastFullScanAt: value.LastFullScanAt, MediaKind: (*gen.LibraryMediaKind)(value.MediaKind),
			MissingFiles: value.MissingFiles, Mode: (*gen.LibraryScanMode)(value.Mode), Path: value.Path,
			QueuedAt: value.QueuedAt, ReadOnly: value.ReadOnly, RootId: value.RootId, StartedAt: value.StartedAt,
			Status: gen.LibraryScanStatus(value.Status), Trigger: value.Trigger, UnmappedFiles: value.UnmappedFiles,
			Watch: value.Watch, WatcherNode: value.WatcherNode,
		})
	}
	return result
}

func MissingFilesToWire(values []scanning.MissingFile) gen.MissingFileList {
	result := gen.MissingFileList{Files: make([]gen.MissingFile, 0, len(values))}
	for _, value := range values {
		result.Files = append(result.Files, gen.MissingFile{
			Id: value.Id, RootId: value.RootId, Path: value.Path, ItemId: value.ItemId,
			SizeBytes: value.SizeBytes, MissingSince: value.MissingSince, DeleteAfter: value.DeleteAfter,
			Title: value.Title, Year: value.Year, MediaKind: (*gen.LibraryMediaKind)(value.MediaKind), Episodes: value.Episodes,
		})
	}
	return result
}

func UnmappedFilesToWire(values []scanning.UnmappedFile) gen.UnmappedFileList {
	result := gen.UnmappedFileList{Files: make([]gen.UnmappedFile, 0, len(values))}
	for _, value := range values {
		result.Files = append(result.Files, gen.UnmappedFile{
			RootId: value.RootId, Path: value.Path, Folder: value.Folder, Reason: gen.UnmappedFileReason(value.Reason),
			SizeBytes: value.SizeBytes, FirstSeen: value.FirstSeen, ItemId: value.ItemId,
		})
	}
	return result
}
