package topology

import (
	"fmt"
	"maps"
	"slices"

	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

// Review adds operator-facing checks that do not change file selection.
func Review(snapshot shoko.Snapshot, plan Plan) []Diagnostic {
	issues := append([]Diagnostic{}, plan.Diagnostics...)
	for _, scope := range slices.Sorted(maps.Keys(plan.Layouts)) {
		owner, _, _ := identity.ParseProviderID(scope)
		layout := plan.Layouts[scope]
		if _, year := ShowTitleYear(snapshot.Groups[owner.GroupID], layout.OrderedMembers); year == 0 {
			issues = append(issues, Diagnostic{Code: "undated_show", Severity: "warning", SeriesID: layout.OrderedMembers[0].IDs.ID, Message: fmt.Sprintf("%s has no release year. Check the AniDB air date.", scope)})
		}
	}
	for _, f := range snapshot.Files {
		if len(f.Locations) > 0 && !slices.ContainsFunc(f.Locations, func(l shoko.Location) bool { return l.IsAccessible }) {
			issues = append(issues, Diagnostic{Code: "inaccessible_location", FileID: f.ID, Severity: "warning", Message: "Shoko reports no accessible location. Check the managed folder."})
		}
		if f.IsVariation {
			issues = append(issues, Diagnostic{Code: "variation", Severity: "info", FileID: f.ID, Message: "Confirm this variation is a separate release or a required part."})
		}
		if len(f.SeriesIDs) == 0 {
			issues = append(issues, Diagnostic{Code: "unmatched", Severity: "warning", FileID: f.ID, Message: "No series binding. Review the file in Shoko."})
		}
		for _, series := range f.SeriesIDs {
			for _, ep := range series.EpisodeIDs {
				if ep.ID == nil || *ep.ID <= 0 {
					issues = append(issues, Diagnostic{Code: "null_episode_id", Severity: "warning", FileID: f.ID, Message: "Missing ShokoEpisodeID. Check the AniDB cross-reference."})
				}
				if splitPart(ep.Percentage) {
					issues = append(issues, Diagnostic{Code: "split_file", Severity: "info", FileID: f.ID, EpisodeID: pointerValue(ep.ID), Message: "Check split-file coverage and playback order."})
				}
			}
		}
	}
	for _, e := range plan.Entries {
		if e.PartNumber > 0 {
			issues = append(issues, Diagnostic{Code: "movie_part", Severity: "info", FileID: e.ShokoFileID, Message: fmt.Sprintf("Confirm movie stack part %d.", e.PartNumber)})
		}
	}
	return issues
}
