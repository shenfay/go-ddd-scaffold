package main

import (
	"log"

	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

// 本进程只提供 Swagger UI，不参与文档生成：`make swagger gen` 以
// `swag init -g cmd/api/main.go` 为唯一入口，通用文档注解（title / version /
// host / basePath / securityDefinitions）的唯一来源是 cmd/api/main.go。
// 这里曾有一份逐行相同的注解副本，改标题只改一处就会让产物与预期漂移，
// 因此删除——新增或调整通用注解请只改 cmd/api/main.go。

func main() {
	r := gin.Default()

	// 注册 Swagger 路由
	r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))

	log.Println("Swagger UI available at http://localhost:8080/swagger/index.html")

	if err := r.Run(":8080"); err != nil {
		log.Fatalf("Failed to start server: %v", err)
	}
}
