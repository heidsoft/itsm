package bootstrap

import (
	"itsm-backend/config"
	service "itsm-backend/internal/services"
)

// passwordResetEmailConfig 把 SMTP 配置映射为邮件服务配置。
// ValidateConfig 要求 Host/Port/Username/From 四字段非空，映射必须覆盖它们，
// 否则注入后 ForgotPassword 仍在查询用户之前返回 503（防账号枚举通道需保留）。
func passwordResetEmailConfig(smtp config.SMTPConfig) service.EmailConfig {
	return service.EmailConfig{
		Host:     smtp.Host,
		Port:     smtp.Port,
		Username: smtp.Username,
		Password: smtp.Password,
		From:     smtp.FromEmail,
		FromName: smtp.FromName,
	}
}
