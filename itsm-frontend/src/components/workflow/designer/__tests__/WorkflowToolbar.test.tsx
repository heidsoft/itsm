import React from 'react';
import { fireEvent, render, screen, waitFor } from '@/lib/test-utils';
import WorkflowToolbar from '../WorkflowToolbar';

function setup() {
  return {
    workflow: {
      id: 'leave',
      name: '请假审批',
      status: 'active' as const,
      version: '3',
      xml: '<xml/>',
      description: '',
      category: 'hr',
      createdAt: '',
      updatedAt: '',
      createdBy: '',
      tags: [],
    },
    onSave: jest.fn(),
    onSaveAndDeploy: jest.fn(),
    onDeploy: jest.fn(),
    saving: false,
    deploying: false,
    currentXML: '<xml/>',
  };
}

it('已部署流程有修改时需确认保存并部署，不能直接重新部署旧版本', async () => {
  const props = setup();
  render(<WorkflowToolbar {...props} hasChanges />);
  fireEvent.click(screen.getByRole('button', { name: /保存并部署/ }));
  expect(props.onSaveAndDeploy).not.toHaveBeenCalled();
  expect(await screen.findByText(/「请假审批」/)).toBeInTheDocument();
  fireEvent.click(screen.getByRole('button', { name: '确认部署' }));
  await waitFor(() => expect(props.onSaveAndDeploy).toHaveBeenCalledTimes(1));
  expect(props.onDeploy).not.toHaveBeenCalled();
});

it('序列化失败时阻止重新部署，取消确认不会发布', async () => {
  const props = setup();
  const { rerender } = render(<WorkflowToolbar {...props} serializeBlocked />);
  expect(screen.getByRole('button', { name: /重新部署/ })).toBeDisabled();
  rerender(<WorkflowToolbar {...props} />);
  fireEvent.click(screen.getByRole('button', { name: /重新部署/ }));
  fireEvent.click(await screen.findByRole('button', { name: '继续编辑' }));
  expect(props.onDeploy).not.toHaveBeenCalled();
});
