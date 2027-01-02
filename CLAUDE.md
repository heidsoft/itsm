# CloudMesh ITSM · Claude Code

会话尚未加载[公共规范](./AGENTS.md)时先读取，按 §6 选择领域细则。

.claude/settings.json 在 PreToolUse 为编辑工具配置认领检查。
启动 Claude Code 时传入本会话的 ITSM_SESSION_ID，保持与账本一致。
Shell 写入不在该匹配范围，钩子放行不能证明已认领。
选择 .claude/agents/ 角色时只补任务范围、归属和证据位置。
