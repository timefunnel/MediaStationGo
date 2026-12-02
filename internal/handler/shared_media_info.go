package handler

import (
	"net/http"

	"github.com/ShukeBta/MediaStationGo/internal/service"
	"github.com/gin-gonic/gin"
)

func registerSharedMediaInfoRoutes(admin *gin.RouterGroup, svc *service.Container) {
	group := admin.Group("/shared-media-info")
	group.Use(func(c *gin.Context) {
		if svc == nil || svc.SharedMediaInfo == nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "共享媒体信息服务不可用"})
			return
		}
		c.Next()
	})
	group.GET("", func(c *gin.Context) {
		result, err := svc.SharedMediaInfo.Snapshot(c.Request.Context(), c.Query("library_id"))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, result)
	})
	group.POST("/fill", func(c *gin.Context) {
		var req struct {
			LibraryID string `json:"library_id"`
			Limit     int    `json:"limit"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数无效"})
			return
		}
		if req.Limit < 1 || req.Limit > 200 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "每轮媒体数必须在 1～200 之间"})
			return
		}
		result, err := svc.SharedMediaInfo.Fill(c.Request.Context(), req.LibraryID, req.Limit)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error(), "result": result})
			return
		}
		c.JSON(http.StatusOK, result)
	})
}
