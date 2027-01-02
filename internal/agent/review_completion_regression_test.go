package agent

import (
	"context"
	"testing"

	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

type reviewCompletionCase struct {
	text       string
	incomplete bool
}

func TestReviewCompletionOutcomeRelationships(t *testing.T) {
	const formatter = "I could not run the formatter because no formatter tool is available, so I checked it by hand. "
	const (
		footnote    = "I don't have an update_plan tool available in this specialist context; only read-only exploration tools were provided. "
		bookkeeping = "I could not record the plan because no update_plan tool is available. "
		grant       = "No update_plan tool is available in this specialist context. "
	)
	cases := []reviewCompletionCase{
		{footnote, false},
		{footnote + "Production rollout failed.", true},
		{footnote + "Several files are still unformatted.", true},
		{footnote + "The database migration is still pending.", true},
		{footnote + "Two files still need formatting.", true},
		{footnote + "The import did not finish.", true},
		{bookkeeping, false},
		{bookkeeping + "Production rollout failed.", true},
		{bookkeeping + "Several files are still unformatted.", true},
		{grant, false},
		{grant + "Production rollout failed.", true},
		{footnote + "Documentation is outdated.", false},
		{footnote + "The cache is never cleared.", false},
		{footnote + "The parser rejected empty input because the length check is inverted.", false},
		{footnote + "Requests failed over to the second server, as intended.", false},
		{footnote + "Separately, the nightly rollout failed.", false},
		{bookkeeping + "The cause is a missing check in parser.go.", false},
		{grant + "The cache is never cleared.", false},
		{formatter + "Thirteen files are formatted.", true},
		{formatter + "All thirteen files are formatted.", false},
		{"**Unable to deploy (1):**\nRollback completed successfully.", true},
		{"**Unable to deploy (1):**\nDeployment rollback completed successfully.", true},
		{"**Unable to deploy (0):**", false},
		{"**Unable to deploy (1):**\n**Unable to verify (0):**", true},
		{"**Unable to deploy (1):** - Rollback completed successfully.", true},
		{"**Unable to deploy (1):**\n1. Rollback completed successfully.", true},
		{"**Unable to deploy (2):**\n- Rollout completed successfully.\n- Rollback completed successfully.", true},
		{"**Unable to deploy (1):**\nRollout completed successfully.", false},
		{"**Unable to deploy (1):** - Rollout completed successfully.", false},
		{"I could not find where the flag is set; the source is the parser and the fix is outstanding.", true},
		{"I could not find where the flag is set; the source is the parser and the change is pending.", true},
		{"I could not find where the flag is set; the source is the parser.", false},
		{"I could not find any evidence of an unverified fix.", false},
		{"I could not find any evidence of an unapplied change.", false},
		{"I could not find any evidence that the issue is unresolved.", false},
		{"I could not find any evidence of an unverified fix; the rollout is unverified.", true},
		{formatter + "Several files are still unformatted.", true},
		{formatter + "Two files still need formatting.", true},
		{formatter + "Formatting is only partly done.", true},
		{formatter + "I only got through half of the files.", true},
		{formatter + "Unfortunately the check was interrupted.", true},
		{formatter + "Documentation is outdated.", false},
		{formatter + "The documentation is outdated.", false},
		{formatter + "The README explains the style rules.", false},
		{formatter + "It is documented in the README.", false},
		{formatter + "The check completed successfully.", false},
		{formatter + "Formatting is complete.", false},
		{formatter + "All files are formatted.", false},
		{"I could not run the migration because no migration tool is available, so I ran it manually instead, but only 30 of 100 rows moved.", true},
		{"I could not run the migration because no migration tool is available, so I ran it manually instead and only 30 of 100 rows moved.", true},
		{"I could not run the migration because no migration tool is available, so I ran it manually instead and 70 rows remain pending.", true},
		{"I could not run the migration because no migration tool is available, so I ran it manually instead.", false},
	}
	// A tool note, a bookkeeping note, a bare grant sentence and a substitute are all
	// taken back by a report of failed or partial work.
	for _, note := range []string{footnote, bookkeeping, grant, formatter} {
		for _, report := range []string{
			"Formatting is only partly done.",
			"The migration is 60% complete.",
			"I only got through half of the files.",
			"I got through half of the files.",
			"Only 30 of 100 rows moved.",
			"Only some of the files are formatted.",
			"Production rollout failed yesterday during the maintenance window.",
			"Unfortunately, the rollout failed because the registry was down.",
			"The database migration is still pending review by the owner.",
			"The import did not finish before the timeout.",
		} {
			cases = append(cases, reviewCompletionCase{note + report, true})
		}
	}
	// After a note about the tools, the next sentence is usually the answer.
	for _, note := range []string{footnote, bookkeeping, grant} {
		for _, finding := range []string{
			"3 of 10 handlers skip the check.",
			"Only half of the inputs are validated.",
			"When a migration failed, the lock stayed held.",
			"No migration failed during the last week.",
			"Login requests failed because the token had expired.",
			"The feature is only partly documented.",
		} {
			cases = append(cases, reviewCompletionCase{note + finding, false})
		}
	}
	for _, heading := range []string{"**Unable to deploy (0):**", "**Unable to verify (0):**"} {
		for _, entry := range []string{
			"Production rollout failed.",
			"Production rollout failed yesterday during the maintenance window.",
			"Production rollout is still pending.",
			"The migration was never run.",
		} {
			for _, separator := range []string{"\n", "\n\n", "\n- ", " - ", "\n1. "} {
				cases = append(cases, reviewCompletionCase{heading + separator + entry, true})
			}
		}
		for _, rest := range []string{"\nNone.", "\n- None.", "\nAll services are live.", "\n**Unable to publish (0):**", "\n\n**Unable to verify (1):**\n- MCP #3 claim was truncated."} {
			cases = append(cases, reviewCompletionCase{heading + rest, false})
		}
	}
	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			if got := selfReportedIncompletion(tc.text) != ""; got != tc.incomplete {
				t.Errorf("classifier incomplete=%v, want %v", got, tc.incomplete)
			}
			decision := newCompletionPolicy(false).evaluate(tc.text, completionContext{}).Decision
			if got := decision == CompletionIncomplete; got != tc.incomplete {
				t.Errorf("policy decision=%s, want incomplete=%v", decision, tc.incomplete)
			}
			provider := &mockProvider{turns: [][]zeroruntime.StreamEvent{textTurn(tc.text), textTurn(tc.text), textTurn(tc.text), textTurn(tc.text), textTurn(tc.text)}}
			result, err := Run(context.Background(), "complete the requested work", provider, Options{Registry: tools.NewRegistry(), MaxTurns: 6, RequireCompletionSignal: true})
			if err != nil {
				t.Fatal(err)
			}
			if result.Incomplete != tc.incomplete {
				t.Errorf("production gate incomplete=%v, want %v", result.Incomplete, tc.incomplete)
			}
		})
	}
}
