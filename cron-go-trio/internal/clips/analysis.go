package clips

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/media"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var errEmpty = errors.New("Audio analysis returned zero candidates. No credits were charged.")
var twitchVOD = regexp.MustCompile(`^https://(?:www\.)?twitch\.tv/videos/([0-9]+)/?(?:[?#][^[:space:]]*)?$`)

func (f *flow) analyzeVOD(ctx context.Context) error {
	match := twitchVOD.FindStringSubmatch(f.vodURL)
	if match == nil || f.vodID != "" && match[1] != f.vodID {
		return permanent("Invalid Twitch VOD source")
	}
	dir, err := media.VODWorkDir(doc.NewUUID())
	if err != nil {
		return err
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	defer media.CleanupWorkDir(dir)
	path := filepath.Join(dir, "vod.mp4")
	if err = f.active(ctx); err != nil {
		return err
	}
	download, _ := ctx.Value(downloadKey{}).(VODDownloader)
	if download == nil {
		download = f.media.DownloadVOD
	}
	if err = download(ctx, f.vodURL, path, media.VODDownloadTimeout(f.env.Vars)); err != nil {
		return err
	}
	total, err := f.media.MediaDuration(ctx, path, 0)
	if err != nil {
		return err
	}
	if total < 5 {
		return permanent("The VOD is too short for a clip.")
	}
	language := doc.String(f.user, "language")
	sound := filepath.Join(dir, "audio.mp3")
	var discovered []candidate
	for core := 0.; core < total; core += 300 {
		w := audioWindow(core, total)
		if err = f.active(ctx); err != nil {
			return err
		}
		if err = f.media.ExtractAudioSegment(ctx, path, sound, w.start, w.duration, 0); err != nil {
			return err
		}
		local, err := analyze(ctx, f, audio, sound, audioPrompt(language, w), func(v any) ([]candidate, error) { return parseAudio(v, w) })
		if err != nil {
			return err
		}
		for _, c := range local {
			discovered = append(discovered, c.shift(w.start))
		}
		if err = os.Remove(sound); err != nil {
			return err
		}
	}
	selected := shortlist(discovered, total)
	records := make([]bson.M, len(selected))
	for i, c := range selected {
		records[i] = bson.M{"_id": bson.NewObjectID(), "startSeconds": doc.NumberValue(c.Start), "endSeconds": doc.NumberValue(c.End),
			"reason": c.Reason, "audioConfidence": doc.NumberValue(c.Confidence), "videoApproved": false, "videoWhy": "", "s3Key": "", "previewUrl": "",
			"status": "pending", "twitchClipID": "", "created_at": f.now()}
	}
	// Persist every candidate ID before any preview can reach object storage.
	if err = f.save(ctx, bson.M{"candidateCount": len(records), "candidates": records}); err != nil {
		return err
	}
	if len(records) == 0 {
		if err = f.save(ctx, bson.M{"status": "failed", "errorMessage": errEmpty.Error(), "completedAt": f.now()}); err != nil {
			return err
		}
		return errEmpty
	}
	approved := []candidate{}
	for i, c := range selected {
		cut, err := f.review(ctx, path, dir, language, total, c, records[i], approved)
		if err != nil {
			return err
		}
		if cut != nil {
			approved = append(approved, *cut)
		}
		if err = f.save(ctx, bson.M{"approvedCount": len(approved), "candidates." + doc.FormatInt(int64(i)): records[i]}); err != nil {
			return err
		}
	}
	now := f.now()
	if err = f.save(ctx, bson.M{"status": "completed", "analysisCompletedAt": now, "completedAt": now, "approvedCount": len(approved)}); err != nil {
		return err
	}
	f.completed = true
	return nil
}

func (f *flow) review(ctx context.Context, path, dir, language string, total float64, c candidate, record bson.M, approved []candidate) (*candidate, error) {
	start, duration, local := c.review(total)
	review := filepath.Join(dir, "review.mp4")
	if err := f.active(ctx); err != nil {
		return nil, err
	}
	if err := f.media.RenderReviewWindow(ctx, path, review, start, duration, 0); err != nil {
		return nil, err
	}
	result, err := analyze(ctx, f, video, review, videoPrompt(language, duration, local), func(v any) (verdict, error) { return parseVideo(v, duration, local) })
	if err != nil {
		return nil, err
	}
	if err = os.Remove(review); err != nil {
		return nil, err
	}
	cut := candidate{Start: start + result.Start, End: math.Min(total, start+result.End)}
	record["videoWhy"], record["status"] = result.Why, "rejected"
	if !result.Approved {
		return nil, nil
	}
	if slices.ContainsFunc(approved, func(other candidate) bool { return duplicate(other, cut) }) {
		record["videoWhy"] = "This moment is already in another clip."
		if language == "es" {
			record["videoWhy"] = "Este momento ya está incluido en otro clip."
		}
		return nil, nil
	}
	if result.Title != "" {
		record["reason"] = result.Title
	}
	record["videoApproved"], record["status"] = true, "approved"
	record["startSeconds"], record["endSeconds"] = doc.NumberValue(cut.Start), doc.NumberValue(cut.End)
	preview := filepath.Join(dir, "preview.mp4")
	if err = f.active(ctx); err != nil {
		return nil, err
	}
	if err = f.media.CutVideoSegment(ctx, path, preview, cut.Start, cut.End, 0); err != nil {
		return nil, err
	}
	scope, err := prefix(f.rec)
	if err != nil {
		return nil, err
	}
	key := scope + shared.ObjectIDString(record["_id"]) + ".mp4"
	if err = f.active(ctx); err != nil {
		return nil, err
	}
	uploadCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	uploaded, err := f.objects.UploadPreview(uploadCtx, key, preview)
	if err != nil {
		return nil, errors.New("Failed to upload clip preview")
	}
	record["s3Key"], record["previewUrl"] = key, uploaded
	if err = os.Remove(preview); err != nil {
		return nil, err
	}
	return &cut, nil
}
