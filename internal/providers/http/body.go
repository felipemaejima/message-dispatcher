package http

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
)

// errors[].field is the JSON path, not the Go one. "" makes the validator keep
// the Go name: encoding/json's key for an untagged field, and the only name of a
// json:"-" field, which never reaches the JSON.
func init() {
	binding.Validator.Engine().(*validator.Validate).RegisterTagNameFunc(func(f reflect.StructField) string {
		tag := f.Tag.Get("json")
		if tag == "-" {
			return ""
		}
		name, _, _ := strings.Cut(tag, ",")
		return name
	})
}

// maxBody caps every request body.
const maxBody = 1 << 20

func limitBody(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBody)
}

// bind decodes the JSON body, one value and nothing after it, into v and checks
// its binding tags. Its error is a problem, or the *http.MaxBytesError that
// handle turns into a 413.
func bind(c *gin.Context, v any) error {
	dec := json.NewDecoder(c.Request.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if _, tail := dec.Token(); tail == nil {
			err = errors.New("json: data after the value")
		} else if tail != io.EOF {
			err = tail
		}
	}
	if err == nil {
		err = binding.Validator.ValidateStruct(v)
	}
	var tooLarge *http.MaxBytesError
	var broken validator.ValidationErrors
	switch {
	case err == nil:
		return nil
	case errors.As(err, &tooLarge):
		return err
	case errors.As(err, &broken):
		errs := make([]domain.FieldError, len(broken))
		for i, e := range broken {
			_, path, _ := strings.Cut(e.Namespace(), ".") // drops the Go struct name
			errs[i] = domain.FieldError{Field: path, Rule: e.Tag()}
		}
		return invalid(errs...)
	// ponytail: matches encoding/json's message and has no path, because the decoder
	// gives neither a type nor the path; field the key when encoding/json/v2 lands.
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return invalid(domain.FieldError{Rule: "unknown"})
	}
	return invalid(domain.FieldError{Rule: "json"})
}
