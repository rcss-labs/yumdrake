package api

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// inputView is one answer to a job's input, as the run page, the approvals
// page and the command line show it. Value is the text that fills the
// placeholders: an integer as digits, a boolean as true or false. Answers are
// not secret.
type inputView struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	Type  string `json:"type"`
	Value string `json:"value"`
}

// shapeInputs lists the stored answers of a run in the order the job declares
// its inputs. A job snapshot that cannot be read, or an input the snapshot no
// longer declares, shows nothing: it only explains the run. Always a list.
func shapeInputs(snapshot, stored []byte) []inputView {
	views := []inputView{}
	var job spec.Job
	if len(snapshot) == 0 || json.Unmarshal(snapshot, &job) != nil {
		return views
	}
	values, err := engine.DecodeInputs(stored)
	if err != nil {
		return views
	}
	for _, input := range job.Inputs {
		if value, ok := values[input.Name]; ok {
			views = append(views, inputView{Name: input.Name, Title: input.Title, Type: input.Type, Value: value})
		}
	}
	return views
}

// inputTexts turns the answers of a request (JSON text, numbers and booleans)
// into the text each fills in. A value of another shape is a problem named by
// its input; every other rule is the job's, checked by the engine.
func inputTexts(given map[string]any) (map[string]string, *engine.InputsError) {
	texts := make(map[string]string, len(given))
	var problems spec.Problems
	for name, value := range given {
		switch v := value.(type) {
		case string:
			texts[name] = v
		case bool:
			texts[name] = strconv.FormatBool(v)
		case float64:
			texts[name] = strconv.FormatFloat(v, 'f', -1, 64)
		case json.Number:
			texts[name] = v.String()
		default:
			problems = append(problems, spec.Problem{Message: fmt.Sprintf("input %q must be a text, a number or true or false", name)})
		}
	}
	if len(problems) > 0 {
		return nil, &engine.InputsError{Problems: problems.Sorted()}
	}
	return texts, nil
}
