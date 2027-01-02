import type { Rule } from 'antd/es/form';
import type { Dayjs } from 'dayjs';
import type {
  CatalogFormField,
  CatalogFormFieldType,
  CatalogFormSchema,
} from '@/types/service-catalog';

/**
 * 服务目录 formSchema 的前端解析、校验与提交提取工具。
 *
 * 与后端 `handlers/service_catalog/form_schema.go` 的 version=1 契约保持逐项一致：
 * 空/nil schema 表示旧目录，不产生任何自定义校验或自定义 formData 键；
 * 损坏的 schema 必须显式报错，禁止前端静默忽略后提交导致后端 400。
 */
export const CATALOG_FORM_SCHEMA_VERSION = 1 as const;
export const CATALOG_FORM_SCHEMA_MAX_FIELDS = 50;
export const CATALOG_FORM_SCHEMA_MAX_OPTIONS = 50;
export const CATALOG_FORM_SCHEMA_MAX_LENGTH_CAP = 4000;

const FIELD_KEY_PATTERN = /^[A-Za-z][A-Za-z0-9_]{0,63}$/;

export const FIELD_TYPES: CatalogFormFieldType[] = ['text', 'number', 'select', 'date', 'textarea'];

export const FIELD_TYPE_LABELS: Record<CatalogFormFieldType, string> = {
  text: '单行文本',
  number: '数字',
  select: '下拉选项',
  date: '日期',
  textarea: '多行文本',
};

/** 与后端 ReservedFormDataKeys 一一对应的通用合规字段保留键。 */
export const RESERVED_FORM_DATA_KEYS = new Set([
  'title', 'reason', 'quantity',
  'expectedAt', 'expected_at',
  'costCenter', 'cost_center',
  'dataClassification', 'data_classification',
  'needsPublicIp', 'needs_public_ip',
  'sourceIpWhitelist', 'source_ip_whitelist',
  'complianceAck', 'compliance_ack',
  'expireAt', 'expire_at',
  'requesterName', 'requester_name',
  'requesterEmail', 'requester_email',
  // priority 是审批求值上下文的内置字段（QA-0499 / QA-0507）：申请表单内置
  // 「优先级」选择器，自定义表单复用同名 key 会让两个 Form.Item 注册同一个
  // 表单值 —— 目录自定义值覆盖用户选择的优先级，审批条件按错误优先级求值。
  'priority',
]);

function toNumber(value: unknown): number | null {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.trim() !== '') {
    const n = Number(value);
    return Number.isFinite(n) ? n : null;
  }
  return null;
}

export interface ParseSchemaResult {
  schema: CatalogFormSchema | null;
  errors: string[];
}

/** 解析并校验管理员配置的 formSchema；空配置返回 schema=null，表示兼容旧目录。 */
export function parseCatalogFormSchema(raw: unknown): ParseSchemaResult {
  if (raw == null || raw === '') return { schema: null, errors: [] };
  if (typeof raw !== 'object' || Array.isArray(raw)) {
    return { schema: null, errors: ['表单 schema 必须是对象'] };
  }
  const obj = raw as Record<string, unknown>;
  if (Object.keys(obj).length === 0) return { schema: null, errors: [] };

  const errors: string[] = [];
  const version = obj.version === undefined ? CATALOG_FORM_SCHEMA_VERSION : toNumber(obj.version);
  if (version !== CATALOG_FORM_SCHEMA_VERSION) {
    errors.push(`不支持的表单 schema 版本，当前仅支持 version=${CATALOG_FORM_SCHEMA_VERSION}`);
  }
  if (!Array.isArray(obj.fields)) {
    return { schema: null, errors: [...errors, '表单 schema 缺少 fields 定义'] };
  }
  if (obj.fields.length > CATALOG_FORM_SCHEMA_MAX_FIELDS) {
    errors.push(`表单字段数量不能超过 ${CATALOG_FORM_SCHEMA_MAX_FIELDS} 个`);
  }

  const seen = new Set<string>();
  const fields: CatalogFormField[] = [];
  obj.fields.forEach((item: unknown, index: number) => {
    const prefix = `第 ${index + 1} 个表单字段`;
    if (item == null || typeof item !== 'object' || Array.isArray(item)) {
      errors.push(`${prefix}格式无效`);
      return;
    }
    const m = item as Record<string, unknown>;
    const key = typeof m.key === 'string' ? m.key.trim() : '';
    if (!FIELD_KEY_PATTERN.test(key)) {
      errors.push(`${prefix}：key 必须以字母开头，仅含字母/数字/下划线，最长 64 字符`);
      return;
    }
    if (seen.has(key)) {
      errors.push(`${prefix}：表单字段 key 重复：${key}`);
      return;
    }
    if (RESERVED_FORM_DATA_KEYS.has(key)) {
      errors.push(`${prefix}：key「${key}」为通用合规字段保留，请改用其他名称`);
      return;
    }
    const label = typeof m.label === 'string' ? m.label.trim() : '';
    if (!label || label.length > 100) {
      errors.push(`${prefix}：label 不能为空且不超过 100 字符`);
      return;
    }
    const type = m.type as CatalogFormFieldType;
    if (!FIELD_TYPES.includes(type)) {
      errors.push(`${prefix}：type 必须是 text / number / select / date / textarea 之一`);
      return;
    }
    const field: CatalogFormField = { key, label, type };
    if (m.required !== undefined) {
      if (typeof m.required !== 'boolean') {
        errors.push(`${prefix}：required 必须是布尔值`);
        return;
      }
      field.required = m.required;
    }
    if (m.placeholder !== undefined && m.placeholder !== null) {
      if (typeof m.placeholder !== 'string' || m.placeholder.length > 200) {
        errors.push(`${prefix}：placeholder 必须是字符串且不超过 200 字符`);
        return;
      }
      field.placeholder = m.placeholder;
    }
    if (type === 'select') {
      if (!Array.isArray(m.options) || m.options.length === 0 || m.options.length > CATALOG_FORM_SCHEMA_MAX_OPTIONS) {
        errors.push(`${prefix}：options 必须是 1 到 ${CATALOG_FORM_SCHEMA_MAX_OPTIONS} 项的数组`);
        return;
      }
      const options = m.options.map(o => (typeof o === 'string' ? o.trim() : ''));
      if (options.some(o => !o)) {
        errors.push(`${prefix}：options 必须全部为非空字符串`);
        return;
      }
      field.options = options;
    } else if (m.options !== undefined && m.options !== null) {
      errors.push(`${prefix}：只有 select 类型支持 options`);
      return;
    }
    if (type === 'number') {
      if (m.min !== undefined && m.min !== null) {
        const min = toNumber(m.min);
        if (min === null) { errors.push(`${prefix}：min 必须是数字`); return; }
        field.min = min;
      }
      if (m.max !== undefined && m.max !== null) {
        const max = toNumber(m.max);
        if (max === null) { errors.push(`${prefix}：max 必须是数字`); return; }
        field.max = max;
      }
      if (field.min !== undefined && field.max !== undefined && field.min > field.max) {
        errors.push(`${prefix}：min 不能大于 max`);
        return;
      }
    }
    if (type === 'text' || type === 'textarea') {
      if (m.maxLength !== undefined && m.maxLength !== null) {
        const maxLength = toNumber(m.maxLength);
        if (maxLength === null || maxLength < 1 || maxLength > CATALOG_FORM_SCHEMA_MAX_LENGTH_CAP || !Number.isInteger(maxLength)) {
          errors.push(`${prefix}：maxLength 必须是 1 到 ${CATALOG_FORM_SCHEMA_MAX_LENGTH_CAP} 的整数`);
          return;
        }
        field.maxLength = maxLength;
      }
    }
    seen.add(key);
    fields.push(field);
  });

  if (errors.length > 0) return { schema: null, errors };
  return { schema: { version: CATALOG_FORM_SCHEMA_VERSION, fields }, errors: [] };
}

/** 将编辑器中的字段列表序列化为后端 formSchema 对象；空字段列表返回 {}（清空配置）。 */
export function serializeCatalogFormSchema(fields: CatalogFormField[]): Record<string, unknown> {
  if (!fields.length) return {};
  return {
    version: CATALOG_FORM_SCHEMA_VERSION,
    fields: fields.map(f => {
      const out: Record<string, unknown> = { key: f.key.trim(), label: f.label.trim(), type: f.type };
      if (f.required) out.required = true;
      if (f.placeholder?.trim()) out.placeholder = f.placeholder.trim();
      if (f.type === 'select' && f.options?.length) {
        out.options = f.options.map(o => o.trim()).filter(Boolean);
      }
      if (f.type === 'number') {
        if (f.min !== undefined && f.min !== null && Number.isFinite(f.min)) out.min = f.min;
        if (f.max !== undefined && f.max !== null && Number.isFinite(f.max)) out.max = f.max;
      }
      if ((f.type === 'text' || f.type === 'textarea') && f.maxLength !== undefined && f.maxLength !== null) {
        out.maxLength = f.maxLength;
      }
      return out;
    }),
  };
}

/** 由 schema 派生 antd Form.Item 校验规则，与后端 ValidateFormSubmission 口径一致。 */
export function buildCatalogFormRules(field: CatalogFormField): Rule[] {
  const label = field.label;
  const rules: Rule[] = [];
  if (field.required) {
    rules.push({
      required: true,
      ...(field.type === 'text' || field.type === 'textarea' ? { whitespace: true } : {}),
      message: `「${label}」为必填项`,
    });
  }
  if (field.type === 'text' || field.type === 'textarea') {
    if (field.maxLength !== undefined) {
      rules.push({ max: field.maxLength, message: `「${label}」长度不能超过 ${field.maxLength} 字符` });
    }
  } else if (field.type === 'number') {
    if (field.min !== undefined) {
      rules.push({ type: 'number', min: field.min, message: `「${label}」不能小于 ${field.min}` });
    }
    if (field.max !== undefined) {
      rules.push({ type: 'number', max: field.max, message: `「${label}」不能大于 ${field.max}` });
    }
  } else if (field.type === 'select') {
    rules.push({
      validator: (_, value: unknown) =>
        !value || (field.options || []).includes(String(value))
          ? Promise.resolve()
          : Promise.reject(new Error(`「${label}」不在允许选项中`)),
    });
  }
  return rules;
}

/** 从表单值中提取 schema 声明的自定义字段，日期统一为 YYYY-MM-DD 字符串。 */
export function extractCustomFormData(
  values: Record<string, unknown>,
  schema: CatalogFormSchema | null,
): Record<string, unknown> {
  if (!schema || !schema.fields.length) return {};
  const result: Record<string, unknown> = {};
  for (const field of schema.fields) {
    const raw = values[field.key];
    if (raw === undefined || raw === null || raw === '') continue;
    if (field.type === 'date') {
      if (typeof raw === 'string') {
        result[field.key] = raw;
      } else if (typeof raw === 'object' && typeof (raw as Dayjs).format === 'function') {
        result[field.key] = (raw as Dayjs).format('YYYY-MM-DD');
      }
    } else if (field.type === 'number') {
      const n = toNumber(raw);
      if (n !== null) result[field.key] = n;
    } else {
      result[field.key] = String(raw);
    }
  }
  return result;
}
