package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/ShukeBta/MediaStationGo/internal/service"
)

type mediaCodePresenceRequest struct {
	LibraryID string   `json:"library_id"`
	Codes     []string `json:"codes"`
}

func mediaCodePresenceHandler(svc *service.Container) gin.HandlerFunc {
	return func(c *gin.Context) {
		var request mediaCodePresenceRequest
		if err := c.ShouldBindJSON(&request); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体必须是 JSON 对象"})
			return
		}
		request.LibraryID = strings.TrimSpace(request.LibraryID)
		items, err := svc.Media.FindVisibleCodePresence(c.Request.Context(), request.LibraryID, request.Codes, mediaVisibilityForRequest(c, svc))
		if errors.Is(err, service.ErrInvalidMediaCodePresence) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, service.ErrMediaNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "媒体库不存在或不可见"})
			return
		}
		if err != nil {
			writeInternalOrCanceled(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"library_id": request.LibraryID, "items": items})
	}
}
