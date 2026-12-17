package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"dimacron/internal/core"
)

const (
	defaultMediaProbeTimeout  = 10 * time.Second
	defaultWorkerProbeTimeout = 20 * time.Second
)

var (
	svgExtRe         = regexp.MustCompile(`(?i)\.svgz?$`)
	movExtRe         = regexp.MustCompile(`(?i)\.mov$`)
	movMimeRe        = regexp.MustCompile(`(?i)^(video/quicktime|video/mov)$`)
	otherISOBrandRe  = regexp.MustCompile(`(?i)^(3g|mj|M4A)`)
	alphaPixFmtRe    = regexp.MustCompile(`^(yuva|rgba|argb|abgr|bgra|ya|gbrap|ayuv|vuya)`)
	notOnWhitelistRe = regexp.MustCompile(`(?i)not on whitelist`)
)

// flexFloat decodes JSON numbers or numeric strings while tolerating "N/A" or null.
type flexFloat struct {
	val float64
	set bool
}

func (f *flexFloat) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		f.val = 0
		f.set = false
		return nil
	}
	var s string
	if trimmed[0] == '"' {
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
	} else {
		s = string(trimmed)
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		f.val = 0
		f.set = false
		return nil
	}
	f.val = v
	f.set = true
	return nil
}

func (f flexFloat) positiveFloat() *float64 {
	if !f.set || f.val <= 0 || math.IsNaN(f.val) || math.IsInf(f.val, 0) {
		return nil
	}
	v := f.val
	return &v
}

func (f flexFloat) positiveInt() int {
	if !f.set || f.val <= 0 || math.IsNaN(f.val) || math.IsInf(f.val, 0) {
		return 0
	}
	return int(f.val)
}

type ffprobeSideData struct {
	Rotation     flexFloat `json:"rotation"`
	SideDataType string    `json:"side_data_type"`
}

type ffprobeDisposition struct {
	AttachedPic int `json:"attached_pic"`
}

type ffprobeStream struct {
	CodecType         string              `json:"codec_type"`
	CodecName         string              `json:"codec_name"`
	Profile           string              `json:"profile"`
	PixFmt            string              `json:"pix_fmt"`
	Width             flexFloat           `json:"width"`
	Height            flexFloat           `json:"height"`
	SampleAspectRatio string              `json:"sample_aspect_ratio"`
	Channels          flexFloat           `json:"channels"`
	BitRate           flexFloat           `json:"bit_rate"`
	AvgFrameRate      string              `json:"avg_frame_rate"`
	RFrameRate        string              `json:"r_frame_rate"`
	Duration          flexFloat           `json:"duration"`
	NbFrames          flexFloat           `json:"nb_frames"`
	ColorTransfer     string              `json:"color_transfer"`
	ColorPrimaries    string              `json:"color_primaries"`
	ColorSpace        string              `json:"color_space"`
	Tags              map[string]string   `json:"tags"`
	SideDataList      []ffprobeSideData   `json:"side_data_list"`
	Disposition       *ffprobeDisposition `json:"disposition"`
}

type ffprobeFormat struct {
	FormatName string            `json:"format_name"`
	Duration   flexFloat         `json:"duration"`
	BitRate    flexFloat         `json:"bit_rate"`
	Size       flexFloat         `json:"size"`
	Tags       map[string]string `json:"tags"`
}

type ffprobeOutput struct {
	Streams []ffprobeStream `json:"streams"`
	Format  *ffprobeFormat  `json:"format"`
}

func lookupTag(tags map[string]string, name string) string {
	for k, v := range tags {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func containerFor(formatName string, headers HeaderFacts, format *ffprobeFormat, opts ProbeOptions) Container {
	if formatName == MovFormat {
		brand := headers.ISOBrand
		if brand == "" && format != nil {
			brand = lookupTag(format.Tags, "major_brand")
		}
		brand = strings.TrimSpace(brand)
		if brand == "qt" || (brand == "" && (movExtRe.MatchString(opts.FileName) || movMimeRe.MatchString(opts.MIMEType))) {
			return ContainerMOV
		}
		if brand != "" && otherISOBrandRe.MatchString(brand) {
			return ContainerOther
		}
		return ContainerMP4
	}
	if formatName == MatroskaFormat {
		if headers.EBMLType != "" {
			return headers.EBMLType
		}
		return ContainerMatroska
	}
	switch formatName {
	case "avi":
		return ContainerAVI
	case "flv":
		return ContainerFLV
	case "asf":
		return ContainerASF
	case "gif":
		return ContainerGIF
	case "apng":
		return ContainerAPNG
	default:
		return ContainerImage
	}
}

// ProbeMediaFile runs a safe, bounded ffprobe with protocol whitelist "file,pipe".
func (t *Toolkit) ProbeMediaFile(ctx context.Context, path string, opts ProbeOptions) (Probe, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultMediaProbeTimeout
	}
	return t.probe(ctx, path, opts, "file,pipe", false)
}

// ProbeWorkerFile runs a safe, bounded worker ffprobe with protocol whitelist
// "file" and the DIMA_MEDIA_OPTIMIZE_CHILD=1 environment marker.
func (t *Toolkit) ProbeWorkerFile(ctx context.Context, path string, opts ProbeOptions) (Probe, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultWorkerProbeTimeout
	}
	return t.probe(ctx, path, opts, "file", true)
}

func (t *Toolkit) probe(ctx context.Context, path string, opts ProbeOptions, protocols string, markChild bool) (Probe, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Probe{}, err
	}

	startedAt := t.clock.Now()
	deadlineCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	mapErr := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if deadlineCtx.Err() != nil || errors.Is(err, ErrTimeout) {
			return &ProbeError{Code: ProbeErrTimeout, Message: "Media probe timed out", Err: err}
		}
		var pe *ProbeError
		if errors.As(err, &pe) {
			return pe
		}
		var cmdErr *CommandError
		if errors.As(err, &cmdErr) && notOnWhitelistRe.MatchString(cmdErr.Stderr) {
			return &ProbeError{Code: ProbeErrUnsupported, Message: "Unsupported media container", Err: err}
		}
		if errors.Is(err, core.ErrDryRun) ||
			errors.Is(err, exec.ErrNotFound) ||
			errors.Is(err, os.ErrNotExist) ||
			errors.Is(err, syscall.ENOENT) ||
			errors.Is(err, syscall.EIO) {
			return err
		}
		return &ProbeError{Code: ProbeErrInvalid, Message: "Could not read the media file", Err: err}
	}

	input, err := filepath.Abs(path)
	if err != nil {
		return Probe{}, mapErr(err)
	}

	if strings.EqualFold(opts.MIMEType, "image/svg+xml") || svgExtRe.MatchString(opts.FileName) {
		return Probe{}, &ProbeError{Code: ProbeErrUnsupported, Message: "SVG has no optimized copy"}
	}

	headers, err := ReadMediaHeaders(deadlineCtx, input)
	if err != nil {
		return Probe{}, mapErr(err)
	}
	if headers.Playlist {
		return Probe{}, &ProbeError{Code: ProbeErrUnsupported, Message: "Playlists are not supported"}
	}

	headerContainer := ContainerImage
	if headers.ImageFormat == "gif" {
		headerContainer = ContainerGIF
	} else if headers.ImageFormat == "png" && headers.Animated {
		headerContainer = ContainerAPNG
	}
	headerFormat := string(headerContainer)
	if headers.ImageFormat == "webp" {
		headerFormat = "webp_pipe"
	} else if headerContainer == ContainerImage {
		headerFormat = "png_pipe"
	}

	var animationDuration *float64
	if headers.Animated && len(headers.FrameDurationsMs) > 0 {
		total := 0.0
		for _, ms := range headers.FrameDurationsMs {
			total += ms / 1000.0
		}
		if !math.IsNaN(total) && !math.IsInf(total, 0) && total > 0 {
			v := total
			animationDuration = &v
		}
	}

	framesCount := 0
	if headers.Frames != nil {
		framesCount = *headers.Frames
	}
	// ffmpeg cannot decode animated WebP, and oversized images should not enter its decoder.
	if (headers.ImageFormat == "webp" && headers.Animated) ||
		(headers.Width > 0 && headers.Height > 0 &&
			(headers.Width > MaxInputImageSide ||
				headers.Height > MaxInputImageSide ||
				framesCount > MaxAnimationFrames ||
				(headers.Animated && int64(headers.Width)*int64(headers.Height)*int64(framesCount) > MaxAnimationPixels))) {
		return Probe{
			FormatName:       headerFormat,
			Container:        headerContainer,
			VCodec:           headers.ImageFormat,
			Width:            float64(headers.Width),
			Height:           float64(headers.Height),
			Alpha:            headers.Alpha,
			Animated:         headers.Animated,
			Frames:           headers.Frames,
			DurationSec:      animationDuration,
			FrameDurationsMs: headers.FrameDurationsMs,
			ProbedAt:         t.clock.Now(),
		}, nil
	}

	remaining := opts.Timeout - t.clock.Now().Sub(startedAt)
	if remaining <= 0 {
		return Probe{}, &ProbeError{Code: ProbeErrTimeout, Message: "Media probe timed out"}
	}

	var env []string
	if markChild {
		env = MediaChildEnv(nil)
	}
	args := []string{
		"-v", "error",
		"-protocol_whitelist", protocols,
		"-format_whitelist", strings.Join(allowedFormats, ","),
		"-enable_drefs", "0",
		"-threads", "4",
		"-max_streams", "64",
		"-max_pixels", strconv.Itoa(MaxInputImageSide * MaxInputImageSide),
		"-show_entries", "format=format_name,duration,bit_rate,size:format_tags=major_brand:" +
			"stream=codec_type,codec_name,profile,pix_fmt,width,height,sample_aspect_ratio,channels,bit_rate,avg_frame_rate,r_frame_rate,duration,nb_frames,color_transfer,color_primaries,color_space:" +
			"stream_disposition=attached_pic:stream_tags=rotate,alpha_mode:stream_side_data=rotation,side_data_type",
		"-of", "json",
		"-i", input,
	}

	res, err := t.runner.Run(ctx, CommandSpec{
		Name:           "ffprobe",
		Args:           args,
		Env:            env,
		Timeout:        remaining,
		MaxStdoutBytes: defaultMaxStdoutBytes,
		TailStdout:     false,
		MaxStderrBytes: defaultMaxStderrBytes,
	})
	if err != nil {
		return Probe{}, mapErr(err)
	}

	var parsed ffprobeOutput
	if err := json.Unmarshal(res.Stdout, &parsed); err != nil {
		return Probe{}, mapErr(err)
	}
	if parsed.Format == nil || parsed.Format.FormatName == "" || !slices.Contains(allowedFormats, parsed.Format.FormatName) {
		return Probe{}, &ProbeError{Code: ProbeErrUnsupported, Message: "Unsupported media container"}
	}
	formatName := parsed.Format.FormatName

	var video *ffprobeStream
	var audio *ffprobeStream
	for i := range parsed.Streams {
		s := &parsed.Streams[i]
		if video == nil && s.CodecType == "video" && (s.Disposition == nil || s.Disposition.AttachedPic == 0) {
			video = s
		}
		if audio == nil && s.CodecType == "audio" {
			audio = s
		}
	}
	if video == nil && audio == nil {
		return Probe{}, &ProbeError{Code: ProbeErrInvalid, Message: "No playable stream"}
	}

	codedWidth := headers.Width
	codedHeight := headers.Height
	if video != nil {
		if w := video.Width.positiveInt(); w > 0 {
			codedWidth = w
		}
		if h := video.Height.positiveInt(); h > 0 {
			codedHeight = h
		}
	}

	rawRotation := 0.0
	rotationFound := false
	if video != nil {
		for _, sd := range video.SideDataList {
			if sd.Rotation.set {
				rawRotation = sd.Rotation.val
				rotationFound = true
				break
			}
		}
		if !rotationFound {
			if rotTag := lookupTag(video.Tags, "rotate"); rotTag != "" {
				if v, ok := parseJSFiniteFloat(rotTag); ok {
					rawRotation = v
				}
			}
		}
	}
	rawRotation = math.Mod(rawRotation, 360)
	rotation := int(((jsRound(rawRotation/90.0)*90)%360 + 360) % 360)

	var displayW, displayH float64
	if codedWidth > 0 && codedHeight > 0 {
		sar := ""
		if video != nil {
			sar = video.SampleAspectRatio
		}
		displayW, displayH = DisplaySize(codedWidth, codedHeight, sar, rotation)
	}

	var durationSec *float64
	if animationDuration != nil {
		durationSec = animationDuration
	} else if formatName != "apng" && headers.ImageFormat == "" {
		durationSec = parsed.Format.Duration.positiveFloat()
		if durationSec == nil && video != nil {
			durationSec = video.Duration.positiveFloat()
		}
	}

	var bitrateKbps *float64
	rawBitrate := parsed.Format.BitRate.positiveFloat()
	if rawBitrate == nil && durationSec != nil {
		if sz := parsed.Format.Size.positiveFloat(); sz != nil {
			b := (*sz * 8.0) / *durationSec
			if !math.IsNaN(b) && !math.IsInf(b, 0) && b > 0 {
				rawBitrate = &b
			}
		}
	}
	if rawBitrate != nil {
		kbps := *rawBitrate / 1000.0
		if !math.IsNaN(kbps) && !math.IsInf(kbps, 0) && kbps > 0 {
			bitrateKbps = &kbps
		}
	}

	var moov *bool
	if formatName == MovFormat {
		if err := ctx.Err(); err != nil {
			return Probe{}, err
		}
		m, merr := MoovAtEnd(input)
		if merr != nil {
			return Probe{}, mapErr(merr)
		}
		moov = m
	}

	var (
		vcodec         string
		vprofile       string
		pixFmt         string
		fps            *float64
		transfer       string
		primaries      string
		colorSpace     string
		hasDolbyVision bool
		alpha          = headers.Alpha
		frames         = headers.Frames
	)
	if video != nil {
		vcodec = video.CodecName
		vprofile = video.Profile
		pixFmt = video.PixFmt
		if rate, ok := AverageFPS(video.AvgFrameRate, video.RFrameRate); ok {
			r := rate
			fps = &r
		}
		transfer = video.ColorTransfer
		primaries = video.ColorPrimaries
		colorSpace = video.ColorSpace
		for _, sd := range video.SideDataList {
			if strings.Contains(sd.SideDataType, "DOVI") {
				hasDolbyVision = true
				break
			}
		}
		if lookupTag(video.Tags, "alpha_mode") == "1" || alphaPixFmtRe.MatchString(video.PixFmt) {
			alpha = true
		}
		if frames == nil {
			if nf := video.NbFrames.positiveInt(); nf > 0 {
				frames = &nf
			}
		}
	}

	var (
		acodec           string
		aprofile         string
		achannels        int
		audioBitrateKbps *float64
	)
	if audio != nil {
		acodec = audio.CodecName
		aprofile = audio.Profile
		achannels = audio.Channels.positiveInt()
		if ab := audio.BitRate.positiveFloat(); ab != nil {
			kbps := *ab / 1000.0
			audioBitrateKbps = &kbps
		}
	}

	return Probe{
		FormatName:       formatName,
		Container:        containerFor(formatName, headers, parsed.Format, opts),
		VCodec:           vcodec,
		VProfile:         vprofile,
		PixFmt:           pixFmt,
		ACodec:           acodec,
		AProfile:         aprofile,
		AChannels:        achannels,
		AudioBitrateKbps: audioBitrateKbps,
		Width:            displayW,
		Height:           displayH,
		CodedWidth:       codedWidth,
		CodedHeight:      codedHeight,
		Rotation:         rotation,
		FPS:              fps,
		BitrateKbps:      bitrateKbps,
		DurationSec:      durationSec,
		MoovAtEnd:        moov,
		Alpha:            alpha,
		HDR:              transfer == "smpte2084" || transfer == "arib-std-b67",
		HasDolbyVision:   hasDolbyVision,
		ColorTransfer:    transfer,
		ColorPrimaries:   primaries,
		ColorSpace:       colorSpace,
		Frames:           frames,
		Animated:         headers.Animated,
		FrameDurationsMs: headers.FrameDurationsMs,
		ProbedAt:         t.clock.Now(),
	}, nil
}
