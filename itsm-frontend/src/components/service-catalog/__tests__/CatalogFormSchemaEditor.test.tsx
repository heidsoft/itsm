import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import CatalogFormSchemaEditor from '../CatalogFormSchemaEditor';
import { parseCatalogFormSchema, serializeCatalogFormSchema } from '@/lib/utils/form-schema';
import type { CatalogFormField } from '@/types/service-catalog';

const Harness = () => {
  const [fields, setFields] = React.useState<CatalogFormField[]>([]);
  const parsed = parseCatalogFormSchema(serializeCatalogFormSchema(fields));
  return (
    <>
      <CatalogFormSchemaEditor fields={fields} onChange={setFields} error={parsed.errors.join('；') || null} />
      <pre data-testid='serialized'>{JSON.stringify(serializeCatalogFormSchema(fields))}</pre>
    </>
  );
};

describe('CatalogFormSchemaEditor', () => {
  it('adds, edits and removes fields with live schema validation', () => {
    render(<Harness />);
    expect(JSON.parse(screen.getByTestId('serialized').textContent || '{}')).toEqual({});

    fireEvent.click(screen.getByRole('button', { name: '添加字段' }));
    expect(screen.getByText(/key 必须以字母开头/)).toBeVisible();

    fireEvent.change(screen.getByLabelText('字段 1 key'), { target: { value: 'vpnAccount' } });
    fireEvent.change(screen.getByLabelText('字段 1 名称'), { target: { value: 'VPN 账号' } });
    fireEvent.click(screen.getByRole('checkbox'));
    const out = JSON.parse(screen.getByTestId('serialized').textContent || '{}');
    expect(out.version).toBe(1);
    expect(out.fields[0]).toMatchObject({ key: 'vpnAccount', label: 'VPN 账号', type: 'text', required: true });

    fireEvent.click(screen.getByRole('button', { name: '删除字段 1' }));
    expect(JSON.parse(screen.getByTestId('serialized').textContent || '{}')).toEqual({});
  });
});
