// CompactionLabel 测试 —— 压缩标签行的交互接线（context-compaction）：
//   - 默认一行标签；summary 非空时可展开/收起查看摘要
//   - in_progress 渲染 spinner（role=status）而非摘要行
//   - 无 summary 的缺省态只渲染标签本身，无展开入口
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';

import { CompactionLabel } from './CompactionLabel';

afterEach(() => cleanup());

describe('CompactionLabel', () => {
  it('summary 非空时默认收起，点击展开显示摘要，再点收起', () => {
    render(<CompactionLabel summary="旧摘要 + 12 条被压缩消息的拼接" />);
    const label = screen.getByTestId('compaction-label');
    expect(label).toHaveTextContent('上下文已压缩');
    expect(screen.queryByTestId('compaction-summary')).toBeNull();

    const toggle = screen.getByRole('button');
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    fireEvent.click(toggle);
    expect(screen.getByTestId('compaction-summary')).toHaveTextContent(
      '旧摘要 + 12 条被压缩消息的拼接',
    );
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByTestId('compaction-summary')).toHaveAttribute(
      'aria-label',
      '压缩摘要',
    );

    fireEvent.click(toggle);
    expect(screen.queryByTestId('compaction-summary')).toBeNull();
  });

  it('in_progress 渲染 role=status 的 spinner 行，不渲染展开按钮与摘要', () => {
    render(<CompactionLabel summary="已生成的旧摘要" status="in_progress" />);
    const label = screen.getByTestId('compaction-label');
    expect(label).toHaveAttribute('role', 'status');
    expect(label).toHaveTextContent('正在压缩上下文');
    expect(screen.queryByRole('button')).toBeNull();
    expect(screen.queryByTestId('compaction-summary')).toBeNull();
  });

  it('无 summary（缺省/null/空白）时只渲染标签行，无展开入口', () => {
    const { rerender } = render(<CompactionLabel />);
    expect(screen.getByTestId('compaction-label')).toHaveTextContent('上下文已压缩');
    expect(screen.queryByRole('button')).toBeNull();

    rerender(<CompactionLabel summary={null} />);
    expect(screen.queryByRole('button')).toBeNull();

    rerender(<CompactionLabel summary="   " />);
    expect(screen.queryByRole('button')).toBeNull();
  });

  it('compactPreview 紧凑模式仍完整渲染交互', () => {
    render(<CompactionLabel summary="紧凑摘要" compactPreview />);
    fireEvent.click(screen.getByRole('button'));
    expect(screen.getByTestId('compaction-summary')).toHaveTextContent('紧凑摘要');
  });
});
