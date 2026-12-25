package agent

import (
	"strings"
	"testing"
)

// A success verb only proves success for the subject in front of it. A subject
// that is negated or covers part of the work must not finalize a run.
func TestSuccessStatementNeedsAWholeSubject(t *testing.T) {
	const formatter = "I could not run the formatter because no formatter tool is available, so I checked it by hand. "
	tests := []struct {
		answer     string
		incomplete bool
	}{
		{"**Unable to deploy (1):**\nNo deployment succeeded.", true},
		{"**Unable to deploy (1):**\nNot every rollout succeeded.", true},
		{"**Unable to deploy (1):**\nOnly the staging rollout succeeded.", true},
		{"**Unable to deploy (2):**\nOne rollout completed successfully.", true},
		{"**Unable to migrate (3):**\nThe first migration succeeded.", true},
		{"**Unable to write (1):**\nNo change was successful.", true},
		{"**Unable to deploy (3):**\n2 rollout completed successfully.", true},
		{"**Unable to deploy (2):**\nNeither deployment succeeded.", true},
		{"**Unable to deploy (1):**\n- No deployment succeeded.", true},
		{formatter + "None of the files are formatted.", true},
		{formatter + "No files were formatted.", true},
		{formatter + "Three of the five files are formatted.", true},
		{formatter + "Some files were formatted.", true},
		{formatter + "Only two files were checked.", true},
		{formatter + "Half the files are formatted.", true},
		{formatter + "Most files are formatted.", true},
		{formatter + "Almost all files are formatted.", true},
		{formatter + "All but one file is formatted.", true},
		{formatter + "Two-thirds of the files are formatted.", true},
		{formatter + "Thirteen files are formatted.", true},
		{formatter + "Twenty-one files are formatted.", true},
		{formatter + "Forty files are formatted.", true},
		{formatter + "A hundred files are formatted.", true},
		{formatter + "One hundred and five files are formatted.", true},
		{formatter + "A dozen files are formatted.", true},
		{formatter + "Dozens of files are formatted.", true},
		{formatter + "A couple of files are formatted.", true},
		{formatter + "A number of files are formatted.", true},
		{formatter + "The majority of files are formatted.", true},
		{formatter + "All 3 of the 5 files are formatted.", true},
		{"**Unable to deploy (20):**\nThirteen rollouts completed successfully.", true},

		{"**Unable to deploy (1):**\nThe deployment succeeded.", false},
		{"**Unable to deploy (1):**\nProduction rollout completed successfully.", false},
		{"**Unable to deploy (2):**\nEvery rollout succeeded.", false},
		{"**Unable to deploy (2):**\nEach deployment was successful.", false},
		{formatter + "All files are formatted.", false},
		{formatter + "All of the files are formatted.", false},
		{formatter + "All three files are formatted.", false},
		{formatter + "All 12 files were checked.", false},
		{formatter + "All thirteen files are formatted.", false},
		{formatter + "All twenty-one files are formatted.", false},
		{formatter + "All two dozen files are formatted.", false},
		{formatter + "All of the 1200 files are formatted.", false},
		{formatter + "Both files are formatted.", false},
		{formatter + "The files were formatted.", false},
		{formatter + "Files are formatted.", false},
	}
	for _, test := range tests {
		t.Run(strings.ReplaceAll(test.answer, "\n", " "), func(t *testing.T) {
			if got := selfReportedIncompletion(test.answer) != ""; got != test.incomplete {
				t.Fatalf("selfReportedIncompletion(%q) incomplete = %v, want %v", test.answer, got, test.incomplete)
			}
		})
	}
}
