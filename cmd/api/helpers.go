package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gunturdwiap/greenlight/internal/validator"
	"github.com/julienschmidt/httprouter"
)

type envelope map[string]any

func (app *application) readIDParam(r *http.Request) (int64, error) {
	params := httprouter.ParamsFromContext(r.Context())
	id, err := strconv.ParseInt(params.ByName("id"), 10, 64)
	if err != nil || id < 1 {
		return 0, errors.New("invalid id parameter")
	}

	return id, nil
}

func (app *application) writeJSON(w http.ResponseWriter, status int, data any, headers http.Header) error {
	js, err := json.Marshal(data, jsontext.WithIndent("\t"))
	if err != nil {
		return err
	}

	js = append(js, '\n')

	maps.Copy(w.Header(), headers)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(js)

	return nil
}

func (app *application) readJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	const maxBytes = 1_048_576
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)

	err := json.UnmarshalRead(r.Body, dst, json.RejectUnknownMembers(true))
	if err == nil {
		return nil
	}

	if maxBytesErr, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return fmt.Errorf("body must not be larger than %d bytes", maxBytesErr.Limit)
	}

	if errors.Is(err, io.EOF) {
		return errors.New("body must be not empty")
	}

	if errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("body contains badly formed JSON")
	}

	if synErr, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		return fmt.Errorf("body contains badly formed JSON (at character %d)", synErr.ByteOffset)
	}

	if semErr, ok := errors.AsType[*json.SemanticError](err); ok {
		if errors.Is(semErr, json.ErrUnknownName) {
			return fmt.Errorf("body contains unknown key %q", semErr.JSONPointer.LastToken())
		}
		if semErr.JSONPointer != "" {
			return fmt.Errorf("body contains incorrect JSON type for field %q", semErr.JSONPointer.LastToken())
		}
		return fmt.Errorf("body contains incorrect JSON type (at character %d)", semErr.ByteOffset)
	}

	return err
}

func (app *application) readString(qs url.Values, key, defaultValue string) string {
	val := qs.Get(key)
	if val == "" {
		return defaultValue
	}
	return val
}

func (app *application) readCSV(qs url.Values, key string, defaultValue []string) []string {
	val := qs.Get(key)
	if val == "" {
		return defaultValue
	}

	return strings.Split(val, ",")
}

func (app *application) readInt(qs url.Values, key string, defaultValue int, v *validator.Validator) int {
	val := qs.Get(key)
	if val == "" {
		return defaultValue
	}

	i, err := strconv.Atoi(val)
	if err != nil {
		v.AddError(key, "must be an integer value")
		return defaultValue
	}

	return i
}

func (app *application) background(fn func()) {
	app.wg.Go(func() {
		defer func() {
			if err := recover(); err != nil {
				app.logger.Error(fmt.Sprintf("%v", err))
			}
		}()

		fn()
	})
}
