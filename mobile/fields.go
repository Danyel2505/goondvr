package mobile

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/server"
)

// The settings screens of the app are drawn from what the server sends (a list of fields with their labels,
// kinds, limits and current values), so a new setting needs no new version of the app.
//
// Only harmless settings are in these lists. On purpose the app cannot read or change cookies, tokens,
// passwords, webhooks, folders, the program paths or the ffmpeg encoder: a lost phone must not be able to
// leak a secret or make the PC run or write something else. Those stay in the web page of the PC.

// Field is one setting of a screen.
type Field struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Type    string   `json:"type"` // "bool", "int", "text" or "choice"
	Group   string   `json:"group"`
	Help    string   `json:"help,omitempty"`
	Min     int      `json:"min"`
	Max     int      `json:"max"`
	Choices []Choice `json:"choices,omitempty"`
	Value   any      `json:"value"`
}

// Choice is one option of a "choice" field; the value is always sent as text.
type Choice struct {
	V string `json:"v"`
	L string `json:"l"`
}

var resolutions = []Choice{{"2160", "4K"}, {"1440", "2K"}, {"1080", "1080p"}, {"720", "720p"}, {"540", "540p"}, {"480", "480p"}, {"240", "240p"}}
var framerates = []Choice{{"30", "30 fps"}, {"60", "60 fps"}}

func boolF(group, key, label, help string, v bool) Field {
	return Field{Key: key, Label: label, Type: "bool", Group: group, Help: help, Value: v}
}
func intF(group, key, label, help string, min, max, v int) Field {
	return Field{Key: key, Label: label, Type: "int", Group: group, Help: help, Min: min, Max: max, Value: v}
}
func textF(group, key, label, help, v string) Field {
	return Field{Key: key, Label: label, Type: "text", Group: group, Help: help, Value: v}
}
func choiceF(group, key, label, help string, cs []Choice, v string) Field {
	return Field{Key: key, Label: label, Type: "choice", Group: group, Help: help, Choices: cs, Value: v}
}

// channelFields lists the settings of one channel with their current values.
func channelFields(st entity.ChannelSettings) []Field {
	d := st.Detect
	return []Field{
		choiceF("Recording", "resolution", "Resolution", "", resolutions, fmt.Sprint(st.Resolution)),
		choiceF("Recording", "framerate", "Frame rate", "", framerates, fmt.Sprint(st.Framerate)),
		intF("Recording", "max_duration", "Split every (minutes)", "0 = no limit", 0, 100000, st.MaxDuration),
		intF("Recording", "max_filesize", "Split every (MB)", "0 = no limit", 0, 10000000, st.MaxFilesize),
		boolF("Automatic", "auto_record", "Record automatically when it goes on air", "", st.AutoRecord),
		boolF("Automatic", "auto_disk_check", "Wait when the disk is nearly full", "Respects the free-space limit of Settings", !st.AutoNoDiskCheck),
		boolF("Image detection", "detect_enabled", "Look at its pictures with the detector", "", d.Enabled),
		textF("Image detection", "detect_model", "Model", "Name of a model of the detector", d.Model),
		choiceF("Image detection", "detect_source", "Picture from", "", []Choice{{"thumb", "The preview picture"}, {"stream", "The recording"}}, d.Source),
		textF("Image detection", "detect_labels", "It counts when it finds", "Labels separated by commas; empty = anything", strings.Join(d.Labels, ", ")),
		intF("Image detection", "detect_min_score", "With at least (%)", "", 1, 100, int(d.MinScore*100+0.5)),
		intF("Image detection", "detect_interval", "Check every (seconds)", "", 2, 3600, d.Interval),
		boolF("Image detection", "detect_gate", "Record only while it matches", "Needs the preview picture", d.Gate),
		intF("Image detection", "detect_idle", "Seconds without a match before it stops", "", 5, 86400, d.Idle),
		boolF("Image detection", "detect_clips", "Cut clips of the matches", "", d.Clips),
		intF("Image detection", "detect_pre", "Seconds before a clip", "", 0, 300, d.Pre),
		intF("Image detection", "detect_post", "Seconds after a clip", "", 0, 300, d.Post),
	}
}

func asInt(v any) (int, error) {
	switch x := v.(type) {
	case json.Number:
		i, err := x.Int64()
		if err != nil || i < -1<<31 || i > 1<<31 {
			return 0, fmt.Errorf("%q is not a whole number", x.String())
		}
		return int(i), nil
	case string:
		var n json.Number = json.Number(strings.TrimSpace(x))
		return asInt(n)
	}
	return 0, fmt.Errorf("a number was expected")
}

func asBool(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case string:
		switch strings.ToLower(x) {
		case "1", "true":
			return true, nil
		case "0", "false":
			return false, nil
		}
	}
	return false, fmt.Errorf("yes or no was expected")
}

func asText(v any) (string, error) {
	if s, ok := v.(string); ok && len(s) <= 1000 {
		return strings.TrimSpace(s), nil
	}
	return "", fmt.Errorf("text was expected")
}

// checkField validates a value against its field and returns it in its natural type.
func checkField(f Field, v any) (any, error) {
	switch f.Type {
	case "bool":
		return asBool(v)
	case "int":
		n, err := asInt(v)
		if err != nil {
			return nil, err
		}
		if n < f.Min || n > f.Max {
			return nil, fmt.Errorf("must be between %d and %d", f.Min, f.Max)
		}
		return n, nil
	case "choice":
		s, err := asText(v)
		if err != nil {
			if n, e2 := asInt(v); e2 == nil {
				s = fmt.Sprint(n)
			} else {
				return nil, err
			}
		}
		for _, c := range f.Choices {
			if c.V == s {
				return s, nil
			}
		}
		return nil, fmt.Errorf("%q is not one of the options", s)
	}
	return asText(v)
}

// parseValues checks every key of a request against the fields; nothing is applied when any is wrong.
func parseValues(fields []Field, in map[string]any) (map[string]any, error) {
	byKey := make(map[string]Field, len(fields))
	for _, f := range fields {
		byKey[f.Key] = f
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		f, ok := byKey[k]
		if !ok {
			return nil, fmt.Errorf("unknown setting %q", k)
		}
		x, err := checkField(f, v)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", f.Label, err)
		}
		out[k] = x
	}
	return out, nil
}

// channelPatch turns the checked values into a change of the channel. The detection block is replaced as a
// whole (that is how the manager takes it), so it starts from the current one and only the sent keys change.
func channelPatch(cur entity.ChannelSettings, v map[string]any) entity.ChannelPatch {
	var p entity.ChannelPatch
	atoi := func(k string) *int {
		if x, ok := v[k]; ok {
			n := x.(int)
			return &n
		}
		return nil
	}
	if x, ok := v["resolution"]; ok {
		n, _ := asInt(x)
		p.Resolution = &n
	}
	if x, ok := v["framerate"]; ok {
		n, _ := asInt(x)
		p.Framerate = &n
	}
	p.MaxDuration, p.MaxFilesize = atoi("max_duration"), atoi("max_filesize")
	if x, ok := v["auto_record"]; ok {
		b := x.(bool)
		p.AutoRecord = &b
	}
	if x, ok := v["auto_disk_check"]; ok {
		b := !x.(bool)
		p.AutoNoDiskCheck = &b
	}
	d, touched := cur.Detect, false
	for k, x := range v {
		if !strings.HasPrefix(k, "detect_") {
			continue
		}
		touched = true
		switch k {
		case "detect_enabled":
			d.Enabled = x.(bool)
		case "detect_model":
			d.Model = x.(string)
		case "detect_source":
			d.Source = x.(string)
		case "detect_labels":
			d.Labels = splitLabels(x.(string))
		case "detect_min_score":
			d.MinScore = float64(x.(int)) / 100
		case "detect_interval":
			d.Interval = x.(int)
		case "detect_gate":
			d.Gate = x.(bool)
		case "detect_idle":
			d.Idle = x.(int)
		case "detect_clips":
			d.Clips = x.(bool)
		case "detect_pre":
			d.Pre = x.(int)
		case "detect_post":
			d.Post = x.(int)
		}
	}
	if touched {
		p.Detect = &d
	}
	return p
}

func splitLabels(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range strings.Split(s, ",") {
		if l = strings.TrimSpace(l); l != "" && !seen[strings.ToLower(l)] {
			seen[strings.ToLower(l)] = true
			out = append(out, l)
		}
	}
	return out
}

func (s *Service) handleChannelSettings(w http.ResponseWriter, r *http.Request, _ Device) {
	c := find(r.PathValue("id"))
	if c == nil {
		writeErr(w, http.StatusNotFound, "that channel does not exist")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"title": c.Username, "fields": channelFields(c.Settings)})
}

func (s *Service) handleChannelSettingsSave(w http.ResponseWriter, r *http.Request, _ Device) {
	c := find(r.PathValue("id"))
	if c == nil {
		writeErr(w, http.StatusNotFound, "that channel does not exist")
		return
	}
	var in map[string]any
	if !decode(w, r, &in) {
		return
	}
	vals, err := parseValues(channelFields(c.Settings), in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := server.Manager.UpdateChannel(c.ChannelID, channelPatch(c.Settings, vals)); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- global settings (a short list of harmless ones)

var finalizeModes = []Choice{{"none", "Keep the recording as it is"}, {"remux", "Remux (fast, no re-encoding)"}, {"transcode", "Transcode (slow)"}}
var recordMethods = []Choice{{"classic", "Classic (default)"}, {"optimized", "Optimized (lighter on CPU and memory)"}}
var containers = []Choice{{"mp4", "MP4"}, {"mkv", "MKV"}}
var presets = []Choice{{"ultrafast", "ultrafast"}, {"superfast", "superfast"}, {"veryfast", "veryfast"}, {"faster", "faster"}, {"fast", "fast"}, {"medium", "medium"}, {"slow", "slow"}}

func globalFields(c *entity.Config) []Field {
	return []Field{
		choiceF("New channels", "default_resolution", "Resolution", "", resolutions, fmt.Sprint(c.Resolution)),
		choiceF("New channels", "default_framerate", "Frame rate", "", framerates, fmt.Sprint(c.Framerate)),
		intF("New channels", "default_max_duration", "Split every (minutes)", "0 = no limit", 0, 100000, c.MaxDuration),
		intF("New channels", "default_max_filesize", "Split every (MB)", "0 = no limit", 0, 10000000, c.MaxFilesize),
		intF("Automatic", "auto_min_free_gb", "Free disk space needed to start automatically (GB)", "", 1, 100000, c.AutoMinFreeGB),
		intF("Automatic", "presence_interval", "Look for channels on air every (seconds)", "0 = the default (60)", 0, 3600, c.PresenceInterval),
		choiceF("Files", "finalize_mode", "When a recording ends", "", finalizeModes, entity.NormalizeFinalizeMode(c.FinalizeMode)),
		choiceF("Files", "record_method", "Recording method", "A change starts a new file", recordMethods, entity.NormalizeRecordMethod(c.RecordMethod)),
		choiceF("Files", "ffmpeg_container", "Container", "", containers, c.FFmpegContainer),
		intF("Files", "ffmpeg_quality", "Transcode quality (lower = better)", "CRF, 0 to 51", 0, 51, c.FFmpegQuality),
		choiceF("Files", "ffmpeg_preset", "Transcode speed", "", presets, c.FFmpegPreset),
		boolF("Notifications", "notify_stream_online", "Notify when a channel goes on air", "", c.NotifyStreamOnline),
		intF("Notifications", "disk_warning_percent", "Disk warning at (%)", "", 1, 99, orDefault(c.DiskWarningPercent, 80)),
		intF("Notifications", "disk_critical_percent", "Disk critical at (%)", "", 1, 99, orDefault(c.DiskCriticalPercent, 90)),
	}
}

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

func (s *Service) handleGlobalSettings(w http.ResponseWriter, r *http.Request, _ Device) {
	writeJSON(w, http.StatusOK, map[string]any{"title": s.ServerName(), "fields": globalFields(server.Config)})
}

func (s *Service) handleGlobalSettingsSave(w http.ResponseWriter, r *http.Request, _ Device) {
	var in map[string]any
	if !decode(w, r, &in) {
		return
	}
	c := server.Config
	vals, err := parseValues(globalFields(c), in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// a warning level above the critical one makes no sense: check the pair as it will be
	warn, crit := orDefault(c.DiskWarningPercent, 80), orDefault(c.DiskCriticalPercent, 90)
	if v, ok := vals["disk_warning_percent"]; ok {
		warn = v.(int)
	}
	if v, ok := vals["disk_critical_percent"]; ok {
		crit = v.(int)
	}
	if warn >= crit {
		writeErr(w, http.StatusBadRequest, "the disk warning level must be lower than the critical one")
		return
	}
	if v, ok := vals["presence_interval"]; ok && v.(int) != 0 && v.(int) < 20 {
		writeErr(w, http.StatusBadRequest, "look for channels every 20 to 3600 seconds (or 0 for the default)")
		return
	}
	cut := false
	for k, v := range vals {
		switch k {
		case "default_resolution":
			c.Resolution, _ = asInt(v)
		case "default_framerate":
			c.Framerate, _ = asInt(v)
		case "default_max_duration":
			c.MaxDuration = v.(int)
		case "default_max_filesize":
			c.MaxFilesize = v.(int)
		case "auto_min_free_gb":
			c.AutoMinFreeGB = v.(int)
		case "presence_interval":
			c.PresenceInterval = v.(int)
		case "finalize_mode":
			c.FinalizeMode = entity.NormalizeFinalizeMode(v.(string))
		case "record_method":
			method := entity.NormalizeRecordMethod(v.(string))
			cut = cut || method != entity.NormalizeRecordMethod(c.RecordMethod)
			c.RecordMethod = method
		case "ffmpeg_container":
			c.FFmpegContainer = v.(string)
		case "ffmpeg_quality":
			c.FFmpegQuality = v.(int)
		case "ffmpeg_preset":
			c.FFmpegPreset = v.(string)
		case "notify_stream_online":
			c.NotifyStreamOnline = v.(bool)
		case "disk_warning_percent":
			c.DiskWarningPercent = v.(int)
		case "disk_critical_percent":
			c.DiskCriticalPercent = v.(int)
		}
	}
	s.mu.Lock()
	save := s.deps.SaveSettings
	s.mu.Unlock()
	if save != nil {
		if err := save(); err != nil {
			writeErr(w, http.StatusInternalServerError, "could not save: "+err.Error())
			return
		}
	}
	if _, ok := vals["presence_interval"]; ok {
		server.Manager.ResetPresence()
	}
	if cut {
		server.Manager.CutRecordings()
	}
	w.WriteHeader(http.StatusNoContent)
}
