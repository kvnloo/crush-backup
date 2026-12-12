package question

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// TestNormalizeRepairsCommonModelMistakes covers the request shapes that
// made half of real question calls fail, each of which the dialog can show
// once repaired.
func TestNormalizeRepairsCommonModelMistakes(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("é", MaxDescriptionLength)
	req := Request{Questions: []Question{
		{Type: "boolean", Text: "Ship it?"},
		{Type: "Multi-Select", Text: "Which?", Choices: []Choice{{Label: "Option A"}, {Label: "Option B"}}},
		{Type: "single_choice", Text: "Pick one", Choices: nil},
		{Type: "", Text: "Pick", Choices: []Choice{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}}},
		{Type: "", Text: "Thoughts?", Description: long},
	}}
	req.normalize()

	q := req.Questions
	require.Equal(t, TypeYesNo, q[0].Type)
	require.Equal(t, TypeMultiChoice, q[1].Type)
	require.Equal(t, []string{"option_a", "option_b"}, []string{q[1].Choices[0].ID, q[1].Choices[1].ID})
	require.Equal(t, TypeFreeText, q[2].Type, "a pick list with no choices asks as free text")
	require.Equal(t, TypeSingleChoice, q[3].Type, "choices without a type mean single choice")
	require.Equal(t, TypeFreeText, q[4].Type)
	require.LessOrEqual(t, len(q[4].Description), MaxDescriptionLength)
	require.True(t, utf8.ValidString(q[4].Description), "clipping never splits a rune")
	require.True(t, strings.HasSuffix(q[4].Description, "…"))
	require.Equal(t, "Ready to go?", req.ConfirmTitle)

	require.NoError(t, req.Validate(), "a repaired request is valid")
}

// TestValidateStillRejectsUnshowableRequests keeps the rules that guard
// what the dialog cannot render.
func TestValidateStillRejectsUnshowableRequests(t *testing.T) {
	t.Parallel()

	for name, q := range map[string]Question{
		"no text":      {Type: TypeFreeText},
		"one choice":   {Type: TypeSingleChoice, Text: "x", Choices: []Choice{{ID: "a", Label: "A"}}},
		"unknown type": {Type: "slider", Text: "x"},
		"dup ids":      {Type: TypeSingleChoice, Text: "x", Choices: []Choice{{ID: "a", Label: "A"}, {ID: "a", Label: "B"}}},
	} {
		req := Request{Questions: []Question{q}}
		req.normalize()
		require.Error(t, req.Validate(), name)
	}

	// A question without a description is fine now.
	req := Request{Questions: []Question{{Type: TypeYesNo, Text: "Proceed?"}}}
	req.normalize()
	require.NoError(t, req.Validate())
}
