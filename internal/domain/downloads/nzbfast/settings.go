package nzbfast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Verify checks the live settings for the default movie category before a new add.
func (client *Client) Verify(ctx context.Context, downloadRoot string) error {
	return client.VerifyForCategory(ctx, Category, downloadRoot)
}

// VerifyForCategory checks the instance-wide settings and the selected category
// before a new add.
func (client *Client) VerifyForCategory(ctx context.Context, category, downloadRoot string) error {
	if !supportedCategory(category) {
		return errors.New("unsupported NZBFast category")
	}
	if err := client.CheckVersion(ctx); err != nil {
		return err
	}
	var result struct {
		Config struct {
			Native map[string]json.RawMessage `json:"nzbfast"`
		} `json:"config"`
	}
	if err := client.request(ctx, http.MethodGet, url.Values{"mode": {"get_config"}}, "", nil, &result); err != nil {
		return err
	}
	values := result.Config.Native
	if values == nil {
		return errors.New("missing live NZBFast settings")
	}
	expected := map[string]string{
		"auto_rename": "false", "rename_junk": "false", "rename_media_only": "false",
		"rename_from_nzb": "false", "early_file_publish": "false", "write_through": "false",
		"heal_auto": "false", "refeed_nzb": "false", "alt_auto_search": "false",
		"alt_auto_switch": "false", "identity_lookup": "false", "index_enabled": "false",
		"spot_enabled": "false", "watchlist_external": "false", "smart_folders": "[]",
		"library_cats": "[]", "move_completed": `""`, "move_completed_cats": `""`,
		"write_through_cats": `""`, "pre_queue_script": `""`, "script": `""`,
		"dupe_scope": `"exact"`, "dupe_action": `"pause"`,
		"history_keep_count": "0", "history_keep_secs": "0",
	}
	root, err := json.Marshal(downloadRoot)
	if err != nil {
		return err
	}
	expected["out_dir"] = string(root)
	var drift []string
	for key, value := range expected {
		if string(values[key]) != value {
			drift = append(drift, key)
		}
	}
	var categories map[string]json.RawMessage
	if err := json.Unmarshal(values["cat_meta"], &categories); err != nil {
		return errors.New("invalid NZBFast category settings")
	}
	var selected struct {
		Dir    string `json:"dir"`
		Rename *bool  `json:"nzb_name"`
		Script string `json:"script"`
	}
	if entry, exists := categories[category]; exists {
		if err := json.Unmarshal(entry, &selected); err != nil {
			return fmt.Errorf("invalid NZBFast category settings: cat_meta.%s", category)
		}
	}
	if selected.Dir != category || selected.Rename == nil || *selected.Rename || (selected.Script != "" && selected.Script != "None") {
		drift = append(drift, "cat_meta."+category)
	}
	if len(drift) > 0 {
		slices.Sort(drift)
		return fmt.Errorf("NZBFast settings drift: %s", strings.Join(drift, ", "))
	}
	return nil
}
