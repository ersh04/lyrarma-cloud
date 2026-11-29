package models

import "testing"

func TestUploadStateMachine(t *testing.T) {
	states := []UploadStatus{UploadInitializing, UploadUploading, UploadFinalizing, UploadCompleted, UploadAborted, UploadFailed}
	allowed := map[[2]UploadStatus]bool{{UploadInitializing, UploadUploading}: true, {UploadInitializing, UploadAborted}: true, {UploadInitializing, UploadFailed}: true, {UploadUploading, UploadFinalizing}: true, {UploadUploading, UploadAborted}: true, {UploadUploading, UploadFailed}: true, {UploadFinalizing, UploadCompleted}: true, {UploadFinalizing, UploadFailed}: true}
	for _, from := range states {
		for _, to := range states {
			if from.CanTransition(to) != allowed[[2]UploadStatus{from, to}] {
				t.Fatalf("invalid transition rule %s -> %s", from, to)
			}
		}
	}
}
