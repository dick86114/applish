import { render } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { ProductIcon } from '../components/ProductIcon';

const product = 'mytoken';
const profile = { product, name: 'MyToken' };

describe('ProductIcon', () => {
  it('renders a validated server icon URL', () => {
    const url = '/p/mytoken/assets/icon-0123456789ab.png';
    const { container } = render(
      <ProductIcon product={product} profile={{ ...profile, iconURL: url }} />,
    );
    const img = container.querySelector('img');
    expect(img).not.toBeNull();
    expect(img).toHaveAttribute('src', url);
    expect(container.querySelector('svg')).toBeNull();
  });

  it('falls back to the monogram SVG for non-conforming or foreign icon URLs', () => {
    for (const iconURL of [
      'https://evil.example/icon.png',
      '//evil.example/icon.png',
      'javascript:alert(1)',
      '/p/other/assets/icon-0123456789ab.png',
      '/p/mytoken/assets/icon-test.png',
      '/admin/icon-192x192.png',
      '/p/mytoken/assets/icon-0123456789ab.png?x=1',
      '/p/mytoken/assets/icon-0123456789ab.svg',
    ]) {
      const { container, unmount } = render(
        <ProductIcon product={product} profile={{ ...profile, iconURL }} />,
      );
      expect(container.querySelector('img')).toBeNull();
      expect(container.querySelector('svg')).not.toBeNull();
      unmount();
    }
  });

  it('rejects an icon URL belonging to another product', () => {
    const { container } = render(
      <ProductIcon
        product="other"
        profile={{ product: 'other', name: 'Other', iconURL: '/p/mytoken/assets/icon-0123456789ab.png' }}
      />,
    );
    expect(container.querySelector('img')).toBeNull();
    expect(container.querySelector('svg')).not.toBeNull();
  });
});
