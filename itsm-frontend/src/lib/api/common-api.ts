/**
 * 通用 API 包装器
 * 兼容旧代码使用
 */

import { httpClient } from './http-client';

// 使用 any 类型避免导入错误
type User = any;
type Department = any;
export interface OrganizationTag {
  id: number;
  name: string;
  code: string;
  description: string;
  color: string;
  tenantId: number;
  createdAt: string;
  updatedAt: string;
}
type AuditLog = any;

export class CommonApi {
  /**
   * 获取用户列表
   */
  static async getUsers(params?: any): Promise<User[]> {
    return httpClient.get('/api/v1/users', params);
  }

  /**
   * 获取用户详情
   */
  static async getUser(id: number): Promise<User> {
    return httpClient.get(`/api/v1/users/${id}`);
  }

  /**
   * 列出用户
   */
  static async listUsers(params?: any): Promise<User[]> {
    return this.getUsers(params);
  }

  /**
   * 获取部门列表
   */
  static async getDepartments(): Promise<Department[]> {
    return httpClient.get('/api/v1/departments');
  }

  /**
   * 获取部门树
   */
  static async getDepartmentTree(): Promise<any[]> {
    return httpClient.get('/api/v1/departments/tree');
  }

  /**
   * 获取标签列表
   */
  static async getTags(): Promise<OrganizationTag[]> {
    const items = await httpClient.get<OrganizationTag[]>('/api/v1/tags');
    if (!Array.isArray(items)) throw new Error('组织标签响应格式错误');
    return items;
  }

  /**
   * 获取审计日志
   */
  static async getAuditLogs(params?: any): Promise<{ items: AuditLog[]; total: number }> {
    return httpClient.get('/api/v1/audit-logs', params);
  }
}

export default CommonApi;
