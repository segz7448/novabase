package core

import (
	"errors"
	"strconv"
	"sync/atomic"
)

var savepointSeq atomic.Uint64

// RunInSavepoint runs fn inside a SQLite savepoint of the transaction bound to
// txApp. When fn fails, only its own writes are undone and the surrounding
// transaction stays usable. The OnComplete callbacks registered by fn still run
// when the transaction ends, but receive fn's error, so no success event fires
// for a write that was rolled back.
//
// stepErr is fn's error. txErr is non-nil only when the savepoint itself could
// not be managed, in which case the whole transaction must be aborted.
func RunInSavepoint(txApp App, fn func() error) (stepErr error, txErr error) {
	info := txApp.TxInfo()
	if info == nil {
		return nil, errors.New("RunInSavepoint requires a transaction")
	}

	name := "nb_sp_" + strconv.FormatUint(savepointSeq.Add(1), 10)
	exec := func(q string) error {
		_, err := txApp.NonconcurrentDB().NewQuery(q).Execute()
		return err
	}
	if err := exec("SAVEPOINT " + name); err != nil {
		return nil, err
	}

	info.mu.Lock()
	mark := len(info.afterFuncs)
	info.mu.Unlock()

	stepErr = fn()

	if stepErr != nil {
		info.mu.Lock()
		for i := mark; i < len(info.afterFuncs); i++ {
			call, failure := info.afterFuncs[i], stepErr
			info.afterFuncs[i] = func(txErr error) error { return call(errors.Join(failure, txErr)) }
		}
		info.mu.Unlock()

		if err := exec("ROLLBACK TO " + name); err != nil {
			return stepErr, err
		}
	}

	return stepErr, exec("RELEASE " + name)
}
