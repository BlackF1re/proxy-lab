package app

import "github.com/gin-gonic/gin"

func uiMessage(c *gin.Context, en, ru string) string {
	if c.GetHeader("X-UI-Language") == "ru" { return ru }
	return en
}

func publishedCount(passed int, exported *int) int {
	if exported != nil { return *exported }
	return passed
}
