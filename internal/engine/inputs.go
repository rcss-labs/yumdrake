package engine

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// InputsError reports every problem with the answers given to a job's inputs:
// an unknown name, a missing required answer, a value out of range, not an
// option or not matching the pattern. Each problem names its input.
type InputsError struct{ Problems spec.Problems }

// Error lists the problems, which already name their inputs.
func (e *InputsError) Error() string {
	messages := make([]string, len(e.Problems))
	for i, problem := range e.Problems {
		messages[i] = problem.Message
	}
	return strings.Join(messages, "; ")
}

// inputsProblems words the problems of spec.Job.CheckInputs as an InputsError.
func inputsProblems(job spec.Job, problems []string) *InputsError {
	list := make(spec.Problems, len(problems))
	for i, message := range problems {
		list[i] = spec.Problem{File: job.File, Message: message}
	}
	return &InputsError{Problems: list}
}

// DecodeInputs reads the stored inputs of a run or a schedule: a JSON object of
// names to text. A row made before inputs existed, or an empty value, has none.
func DecodeInputs(raw []byte) (map[string]string, error) {
	if len(raw) == 0 {
		return map[string]string{}, nil
	}
	inputs := map[string]string{}
	if err := json.Unmarshal(raw, &inputs); err != nil {
		return nil, fmt.Errorf("decode inputs: %w", err)
	}
	return inputs, nil
}

func encodeInputs(inputs map[string]string) []byte {
	if len(inputs) == 0 {
		return []byte("{}")
	}
	encoded, err := json.Marshal(inputs) // a map of texts cannot fail to encode
	if err != nil {
		panic(fmt.Sprintf("encode inputs: %v", err))
	}
	return encoded
}
