package controller

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/service/payload_archive"
	"github.com/gin-gonic/gin"
)

func GetLogPayload(c *gin.Context) {
	userID, err := strconv.Atoi(c.Query("user_id"))
	if err != nil || userID <= 0 {
		c.Status(http.StatusBadRequest)
		return
	}
	part := c.DefaultQuery("part", "meta")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Minute)
	defer cancel()
	object, encoding, err := payload_archive.Open(ctx, c.Param("request_id"), userID, part)
	switch {
	case errors.Is(err, payload_archive.ErrInvalidArchive):
		c.Status(http.StatusBadRequest)
		return
	case errors.Is(err, payload_archive.ErrNotFound):
		c.Status(http.StatusNotFound)
		return
	case err != nil:
		c.Status(http.StatusServiceUnavailable)
		return
	}
	defer object.Close()

	c.Header("X-Content-Type-Options", "nosniff")
	download := c.Query("download") == "1"
	if encoding != "" && !download {
		c.Status(http.StatusUnsupportedMediaType)
		return
	}
	var reader io.Reader = object
	if part != "meta" {
		decoded, err := gzip.NewReader(object)
		if err != nil {
			c.Status(http.StatusBadGateway)
			return
		}
		defer decoded.Close()
		reader = decoded
	}
	if download {
		extension := ".txt"
		if encoding != "" {
			extension = ".bin"
		}
		c.Header("Content-Disposition", `attachment; filename="`+c.Param("request_id")+`-`+part+extension+`"`)
		c.Header("Content-Type", "application/octet-stream")
		if _, err := io.Copy(c.Writer, reader); err != nil {
			if c.Writer.Written() {
				panic(http.ErrAbortHandler)
			}
			c.Header("Content-Disposition", "")
			c.Header("Content-Type", "")
			c.Status(http.StatusBadGateway)
		}
		return
	}
	const previewLimit = 256 << 10
	preview, err := io.ReadAll(io.LimitReader(reader, previewLimit+1))
	if err != nil {
		c.Status(http.StatusBadGateway)
		return
	}
	if len(preview) > previewLimit {
		c.Header("X-Payload-Preview-Truncated", "true")
		end := previewLimit
		for end > previewLimit-utf8.UTFMax && !utf8.RuneStart(preview[end]) {
			end--
		}
		preview = preview[:end]
	}
	c.Data(http.StatusOK, "text/plain; charset=utf-8", preview)
}
