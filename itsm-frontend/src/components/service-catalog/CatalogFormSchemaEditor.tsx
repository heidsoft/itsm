'use client';

import React from 'react';
import { Button, Checkbox, Input, InputNumber, Select, Space, Typography } from 'antd';
import { Plus, Trash2 } from 'lucide-react';
import type { CatalogFormField, CatalogFormFieldType } from '@/types/service-catalog';
import {
  FIELD_TYPE_LABELS,
  FIELD_TYPES,
  serializeCatalogFormSchema,
} from '@/lib/utils/form-schema';

const { Text } = Typography;

interface Props {
  /** 编辑器中的字段列表（由父组件持有，便于随目录表单一起提交/重置）。 */
  fields: CatalogFormField[];
  onChange: (fields: CatalogFormField[]) => void;
  /** 父组件对当前字段列表的校验错误（含 schema 版本/保留键冲突）。 */
  error?: string | null;
}

/**
 * 服务目录申请表单配置编辑器。
 *
 * 只生成 version=1 的字段定义，复用现有 antd 控件；保存时由父组件通过
 * serializeCatalogFormSchema + parseCatalogFormSchema 与后端一致校验。
 * 空字段列表序列化为 {}，表示旧目录兼容（不启用自定义字段校验）。
 */
export default function CatalogFormSchemaEditor({ fields, onChange, error }: Props) {
  const update = (index: number, patch: Partial<CatalogFormField>) => {
    onChange(fields.map((f, i) => (i === index ? { ...f, ...patch } : f)));
  };

  const addField = () => {
    onChange([
      ...fields,
      { key: '', label: '', type: 'text', required: false },
    ]);
  };

  const removeField = (index: number) => {
    onChange(fields.filter((_, i) => i !== index));
  };

  const preview = serializeCatalogFormSchema(fields);

  return (
    <div className='rounded-lg border border-gray-200 bg-gray-50 p-3'>
      <div className='flex items-center justify-between mb-2 flex-wrap gap-2'>
        <div>
          <Text strong>申请表单配置（version={String(preview.version ?? 1)}）</Text>
          <div>
            <Text type='secondary' className='text-xs'>
              留空则沿用通用合规字段；available types：文本/数字/选项/日期/多行文本，必填由后端同规则校验
            </Text>
          </div>
        </div>
        <Button size='small' icon={<Plus />} onClick={addField}>
          添加字段
        </Button>
      </div>

      {fields.map((field, index) => (
        <div
          key={index}
          className='rounded border border-gray-200 bg-white p-2 mb-2'
          data-testid={`catalog-form-field-${index}`}
        >
          <div className='grid grid-cols-1 sm:grid-cols-2 gap-2'>
            <Input
              aria-label={`字段 ${index + 1} key`}
              placeholder='字段 key（如 vpnAccount）'
              value={field.key}
              onChange={e => update(index, { key: e.target.value })}
            />
            <Input
              aria-label={`字段 ${index + 1} 名称`}
              placeholder='显示名称（如 VPN 账号）'
              value={field.label}
              onChange={e => update(index, { label: e.target.value })}
            />
            <Select
              aria-label={`字段 ${index + 1} 类型`}
              value={field.type}
              onChange={(type: CatalogFormFieldType) => {
                const next: CatalogFormField = { key: field.key, label: field.label, type, required: field.required };
                if (type === 'select' && !field.options?.length) next.options = ['选项一'];
                if (type === 'number') {
                  if (field.min !== undefined) next.min = field.min;
                  if (field.max !== undefined) next.max = field.max;
                }
                if ((type === 'text' || type === 'textarea') && field.maxLength !== undefined) {
                  next.maxLength = field.maxLength;
                }
                onChange(fields.map((f, i) => (i === index ? next : f)));
              }}
              options={FIELD_TYPES.map(type => ({ value: type, label: FIELD_TYPE_LABELS[type] }))}
            />
            <Space className='justify-between'>
              <Checkbox
                checked={!!field.required}
                onChange={e => update(index, { required: e.target.checked })}
              >
                必填
              </Checkbox>
              <Button
                size='small'
                danger
                type='text'
                icon={<Trash2 />}
                aria-label={`删除字段 ${index + 1}`}
                onClick={() => removeField(index)}
              >
                删除
              </Button>
            </Space>
          </div>

          <div className='grid grid-cols-1 sm:grid-cols-2 gap-2 mt-2'>
            <Input
              aria-label={`字段 ${index + 1} 提示`}
              placeholder='输入提示（可选）'
              value={field.placeholder || ''}
              onChange={e => update(index, { placeholder: e.target.value })}
            />
            {field.type === 'select' && (
              <Input
                aria-label={`字段 ${index + 1} 选项`}
                placeholder='选项，用英文逗号分隔'
                value={(field.options || []).join(',')}
                onChange={e =>
                  update(index, {
                    options: e.target.value.split(',').map(s => s.trim()).filter(Boolean),
                  })
                }
              />
            )}
            {field.type === 'number' && (
              <>
                <InputNumber
                  aria-label={`字段 ${index + 1} 最小值`}
                  placeholder='最小值（可选）'
                  value={field.min}
                  onChange={v => update(index, { min: v === null ? undefined : Number(v) })}
                  style={{ width: '100%' }}
                />
                <InputNumber
                  aria-label={`字段 ${index + 1} 最大值`}
                  placeholder='最大值（可选）'
                  value={field.max}
                  onChange={v => update(index, { max: v === null ? undefined : Number(v) })}
                  style={{ width: '100%' }}
                />
              </>
            )}
            {(field.type === 'text' || field.type === 'textarea') && (
              <InputNumber
                aria-label={`字段 ${index + 1} 最大长度`}
                placeholder='最大长度（可选）'
                min={1}
                max={4000}
                precision={0}
                value={field.maxLength}
                onChange={v => update(index, { maxLength: v === null ? undefined : Number(v) })}
                style={{ width: '100%' }}
              />
            )}
          </div>
        </div>
      ))}

      {error && <Text type='danger' className='text-xs'>{error}</Text>}
    </div>
  );
}
