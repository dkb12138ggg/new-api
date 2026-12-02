package middleware

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"runtime/debug"
	"syscall"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

func RelayPanicRecover() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if err := recover(); err != nil {
				common.SysLog(common.LogText("panic detected: %v", err))
				common.SysLog(common.LogText("stacktrace from panic: %s", string(debug.Stack())))
				c.JSON(http.StatusInternalServerError, gin.H{
					"error": gin.H{
						"message": fmt.Sprintf("Panic detected, error: %v. Please submit a issue here: https://github.com/Calcium-Ion/new-api", err),
						"type":    "new_api_panic",
					},
				})
				c.Abort()
			}
		}()
		c.Next()
	}
}

// PanicRecover handles unexpected panics without logging request headers.
func PanicRecover() gin.HandlerFunc {
	logger := log.New(common.ErrorLogWriter, "[Recovery] ", log.LstdFlags)
	return func(c *gin.Context) {
		defer func() {
			err := recover()
			if err == nil {
				return
			}
			if err == http.ErrAbortHandler {
				panic(err)
			}
			if failure, ok := err.(error); ok && (errors.Is(failure, syscall.EPIPE) || errors.Is(failure, syscall.ECONNRESET)) {
				_ = c.Error(failure)
				c.Abort()
				return
			}
			logger.Print(common.LogText("panic detected: %v\n%s", err, debug.Stack()))
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"error": gin.H{
					"message": fmt.Sprintf("Panic detected, error: %v. Please submit a issue here: https://github.com/Calcium-Ion/new-api", err),
					"type":    "new_api_panic",
				},
			})
		}()
		c.Next()
	}
}
