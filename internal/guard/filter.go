package guard

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"tim/internal/qbit"
)

// Answers are cut down to fields that are known and harmless. A field that a
// later qBittorrent adds stays inside until someone lists it here.

func keys(s string) map[string]bool {
	m := map[string]bool{}
	for _, k := range strings.Fields(s) {
		m[k] = true
	}
	return m
}

var (
	// Not here: "magnet_uri" and "comment" (may hold the passkey).
	infoKeys = keys(`added_on amount_left auto_tmm availability category completed completion_on content_path
		dl_limit dlspeed download_path downloaded downloaded_session eta f_l_piece_prio files force_start has_metadata hash
		inactive_seeding_time_limit infohash_v1 infohash_v2 isPrivate last_activity max_inactive_seeding_time max_ratio
		max_seeding_time name num_complete num_incomplete num_leechs num_seeds piece_size pieces_have pieces_num popularity
		priority private progress ratio ratio_limit reannounce root_path save_path seeding_time seeding_time_limit
		seen_complete seq_dl share_limit_action size state super_seeding tags time_active total_size total_wasted tracker
		trackers trackers_count up_limit uploaded uploaded_session upspeed`)
	propKeys = keys(`addition_date completion_date creation_date dl_limit dl_speed dl_speed_avg download_path eta has_metadata
		hash infohash_v1 infohash_v2 is_private last_seen name nb_connections nb_connections_limit peers peers_total piece_size
		pieces_have pieces_num popularity private progress reannounce save_path seeding_time seeds seeds_total share_ratio
		time_elapsed total_downloaded total_downloaded_session total_size total_uploaded total_uploaded_session total_wasted
		up_limit up_speed up_speed_avg`)
	fileKeys    = keys(`availability index is_seed name piece_range priority progress size`)
	trackerKeys = keys(`num_downloaded num_leeches num_peers num_seeds status tier url`)
	catKeys     = keys(`name savePath download_path download_path_enabled`)
	// Not here: the silo's own address ("last_external_address_*").
	transferKeys = keys(`connection_status dht_nodes dl_info_data dl_info_speed dl_rate_limit up_info_data up_info_speed up_rate_limit`)
	prefKeys     = keys(`save_path temp_path temp_path_enabled max_ratio_enabled max_ratio max_ratio_act max_seeding_time_enabled
		max_seeding_time max_inactive_seeding_time_enabled max_inactive_seeding_time queueing_enabled dht resume_data_storage_type
		auto_tmm_enabled torrent_content_layout add_stopped_enabled`)
)

const jsonType = "application/json"

type raw = map[string]json.RawMessage

func pick(o raw, allow map[string]bool) (raw, error) {
	out := raw{}
	for k, v := range o {
		if !allow[k] {
			continue
		}
		switch k {
		case "tracker":
			v = redactRaw(v)
		case "url": // only in tracker rows
			v = redactRaw(v)
		case "trackers":
			b, _, err := trackerList(v)
			if err != nil {
				return nil, err
			}
			v = b
		case "files":
			b, _, err := list(fileKeys)(v)
			if err != nil {
				return nil, err
			}
			v = b
		}
		out[k] = v
	}
	return out, nil
}

func object(allow map[string]bool) func([]byte) ([]byte, string, error) {
	return func(b []byte) ([]byte, string, error) {
		var o raw
		if err := json.Unmarshal(b, &o); err != nil {
			return nil, "", err
		}
		p, err := pick(o, allow)
		if err != nil {
			return nil, "", err
		}
		out, err := json.Marshal(p)
		return out, jsonType, err
	}
}

func list(allow map[string]bool) func([]byte) ([]byte, string, error) {
	return func(b []byte) ([]byte, string, error) {
		var l []raw
		if err := json.Unmarshal(b, &l); err != nil {
			return nil, "", err
		}
		out := make([]raw, len(l))
		for i, o := range l {
			p, err := pick(o, allow)
			if err != nil {
				return nil, "", err
			}
			out[i] = p
		}
		j, err := json.Marshal(out)
		return j, jsonType, err
	}
}

// trackerList drops the made-up rows and the tracker's message, and hides passkeys.
func trackerList(b []byte) ([]byte, string, error) {
	var l []raw
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, "", err
	}
	out := []raw{}
	for _, o := range l {
		var u string
		if json.Unmarshal(o["url"], &u) != nil || qbit.PseudoTracker(u) {
			continue
		}
		p, err := pick(o, trackerKeys)
		if err != nil {
			return nil, "", err
		}
		p["msg"] = json.RawMessage(`""`)
		out = append(out, p)
	}
	j, err := json.Marshal(out)
	return j, jsonType, err
}

func categoryMap(b []byte) ([]byte, string, error) {
	var m map[string]raw
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, "", err
	}
	out := map[string]raw{}
	for k, o := range m {
		p, err := pick(o, catKeys)
		if err != nil {
			return nil, "", err
		}
		out[k] = p
	}
	j, err := json.Marshal(out)
	return j, jsonType, err
}

func empty([]byte) ([]byte, string, error) { return nil, "text/plain; charset=UTF-8", nil }

var versionRe = regexp.MustCompile(`^v?[0-9][0-9A-Za-z.+-]{0,39}$`)

func versionText(b []byte) ([]byte, string, error) {
	v := strings.TrimSpace(string(b))
	if !versionRe.MatchString(v) {
		return nil, "", errors.New("not a version")
	}
	return []byte(v), "text/plain; charset=UTF-8", nil
}

var hostRe = regexp.MustCompile(`^([a-z]{2,5})://([A-Za-z0-9.-]{1,253})(:[0-9]{1,5})?(?:/|$)`)

// redact keeps only type, host and port: that is all cross-seed looks at.
func redact(u string) string {
	if m := hostRe.FindStringSubmatch(u); m != nil {
		return m[1] + "://" + maskHost(m[2]) + m[3] + "/"
	}
	return ""
}

func redactRaw(v json.RawMessage) json.RawMessage {
	var u string
	json.Unmarshal(v, &u) // anything that is not text becomes ""
	out, _ := json.Marshal(redact(u))
	return out
}
