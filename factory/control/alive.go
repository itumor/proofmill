package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"
)

// signLasts is how old the last sign of life of a factory that works can be.
const signLasts = 10 * time.Minute

// Sign stores a sign of life of the keeper. Only the loop that does the work may call it: a timer beside it
// would go on when the loop hangs.
func (k *Keeper) Sign() error {
	return k.Say(func(w *Watch) { w.Sign = time.Now().UTC() })
}

// Sign stores a sign of life of a single run, which is no keeper: the file stays when the run ends, and
// Watching does not count it. The caller works alone with the data folder.
func Sign(data string) error {
	return replace(watchFile(data), Watch{Sign: time.Now().UTC()})
}

// Alive says why the factory counts as alive, or as an error why not. It takes no lock and writes nothing.
func Alive(data string) (string, error) {
	if o := Stopped(data); o != nil {
		return o.Error(), nil // a person wants it to do nothing
	}
	w := Watch{}
	b, err := os.ReadFile(watchFile(data))
	if err == nil {
		err = json.Unmarshal(b, &w)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("the last sign of life cannot be read: %w", err)
	}
	if w.Sign.IsZero() {
		return "", fmt.Errorf("no run gave a sign of life in the data folder %s", data)
	}
	age, at := time.Since(w.Sign), w.Sign.UTC().Format("2006-01-02 15:04:05 UTC")
	if age < -signLasts { // the clock went back, and a run that works replaces it within a minute
		return "", fmt.Errorf("the last sign of life is from the future, %s", at)
	}
	if age > signLasts {
		return "", fmt.Errorf("the last sign of life is from %s, %s ago, and it may be %s old", at, age.Round(time.Second), signLasts)
	}
	return "the last sign of life is from " + at, nil
}
