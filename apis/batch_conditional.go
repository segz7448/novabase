package apis

import (
	"errors"
	"fmt"
	"net/http"

	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

// isConditionalBatch reports whether any request needs the step by step runner.
// Plain batches keep the original code path.
func isConditionalBatch(batch []*core.InternalRequest) bool {
	for _, r := range batch {
		if r != nil && (r.When != nil || r.OnError == core.BatchOnErrorContinue) {
			return true
		}
	}
	return false
}

func validateBatchConditions(batch []*core.InternalRequest) error {
	for i, r := range batch {
		if r == nil || r.When == nil {
			continue
		}
		for _, refs := range [][]int{r.When.OK, r.When.Failed} {
			for _, ref := range refs {
				if ref < 0 || ref >= i {
					return validation.Errors{"requests": validation.Errors{
						fmt.Sprint(i): validation.NewError("validation_batch_condition", "A condition may only refer to an earlier request."),
					}}
				}
			}
		}
	}
	return nil
}

type batchStepState int

const (
	batchStepSkipped batchStepState = iota
	batchStepOK
	batchStepFailed
)

func batchConditionMet(c *core.BatchCondition, states []batchStepState) bool {
	if c == nil {
		return true
	}
	for _, i := range c.OK {
		if states[i] != batchStepOK {
			return false
		}
	}
	for _, i := range c.Failed {
		if states[i] != batchStepFailed {
			return false
		}
	}
	return true
}

// processConditional runs the requests one after another, so that each one has
// a final outcome before the next condition is checked. Requests that may fail
// run inside a savepoint. The surrounding transaction is still all-or-nothing:
// an aborting failure rolls back everything.
func (p *batchProcessor) processConditional(activeApp core.App, batch []*core.InternalRequest) error {
	states := make([]batchStepState, len(batch))

	for i, ir := range batch {
		select {
		case <-p.stopCh:
			return errors.New("batch stopped")
		default:
		}

		if ir == nil {
			p.failedIndex = i
			return errors.New("unknown batch request action")
		}

		if !batchConditionMet(ir.When, states) {
			p.results = append(p.results, &BatchRequestResult{Status: http.StatusFailedDependency, Skipped: true})
			continue
		}

		var result *BatchRequestResult
		run := func() (err error) {
			result, err = processInternalRequest(activeApp, p.baseEvent, ir, p.infoContext, func(any) error { return nil })
			return err
		}

		if ir.OnError != core.BatchOnErrorContinue {
			if err := run(); err != nil {
				p.failedIndex = i
				return err
			}
		} else {
			stepErr, txErr := core.RunInSavepoint(activeApp, run)
			if txErr != nil {
				p.failedIndex = i
				return errors.Join(stepErr, txErr)
			}
			if stepErr != nil {
				apiErr := router.ToApiError(stepErr)
				states[i] = batchStepFailed
				p.results = append(p.results, &BatchRequestResult{Status: apiErr.Status, Body: apiErr})
				continue
			}
		}

		states[i] = batchStepOK
		p.results = append(p.results, result)
	}

	return nil
}
