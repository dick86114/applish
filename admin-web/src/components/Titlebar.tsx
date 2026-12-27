import { useEffect, useRef, useState } from 'react';
import type { ProductSummary, SessionInfo } from '../api/types';
import { formatDate } from '../lib/format';
import { IconCheck, IconChevronDown, IconExternal, IconPlus } from './Icons';
import { ProductIcon } from './ProductIcon';

interface TitlebarProps {
  products: ProductSummary[];
  product: ProductSummary;
  host: string;
  session: SessionInfo | null;
  onSwitchProduct: (product: string) => void;
  onOpenCreateProduct: () => void;
}

export function Titlebar({
  products,
  product,
  host,
  session,
  onSwitchProduct,
  onOpenCreateProduct,
}: TitlebarProps) {
  const [menuOpen, setMenuOpen] = useState(false);
  const switchRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    if (!menuOpen) return undefined;
    const onPointerDown = (event: MouseEvent) => {
      if (switchRef.current && !switchRef.current.contains(event.target as Node)) {
        setMenuOpen(false);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setMenuOpen(false);
        triggerRef.current?.focus();
      }
    };
    document.addEventListener('mousedown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [menuOpen]);

  const displayName = product.profile.name || product.product;
  const sessionNote = session?.expiresAt
    ? `会话至 ${formatDate(session.expiresAt)}`
    : '管理 API 同源连接';
  const connectionStatus = `已连接 · ${host}，${sessionNote}`;

  return (
    <header className="titlebar">
      <div className="tb-left">
        <div className="product-switch" ref={switchRef}>
          <button
            ref={triggerRef}
            className="product-btn"
            type="button"
            aria-haspopup="menu"
            aria-expanded={menuOpen}
            onClick={() => setMenuOpen((prev) => !prev)}
          >
            <span className="pb-icon">
              <ProductIcon profile={product.profile} product={product.product} />
            </span>
            <span className="pb-text">
              <span className="pb-name">{displayName}</span>
              <span className="pb-id">{product.product}</span>
            </span>
            <IconChevronDown className="pb-chev" />
          </button>
          {menuOpen ? (
            <div className="menu" role="menu" aria-label="切换产品">
              {products.map((item) => {
                const active = item.product === product.product;
                return (
                  <button
                    key={item.product}
                    className="menu-item"
                    type="button"
                    role="menuitemradio"
                    aria-checked={active}
                    onClick={() => {
                      setMenuOpen(false);
                      if (!active) onSwitchProduct(item.product);
                    }}
                  >
                    <span className="mi-icon">
                      <ProductIcon profile={item.profile} product={item.product} />
                    </span>
                    <span>{item.profile.name || item.product}</span>
                    {active ? <IconCheck className="mi-check" /> : null}
                  </button>
                );
              })}
              <div className="menu-sep" role="separator" />
              <button
                className="menu-item"
                type="button"
                role="menuitem"
                onClick={() => {
                  setMenuOpen(false);
                  onOpenCreateProduct();
                }}
              >
                <span className="mi-plus" aria-hidden="true">
                  <IconPlus />
                </span>
                <span>新增产品…</span>
              </button>
            </div>
          ) : null}
        </div>
      </div>
      <div className="tb-center meta" aria-hidden="true" title={connectionStatus}>
        <span className="dot dot-green" aria-hidden="true" />
        已连接 · {host}
      </div>
      <span className="visually-hidden">{connectionStatus}</span>
      <div className="tb-right">
        <a
          className="tb-link"
          href={`/p/${encodeURIComponent(product.product)}/`}
          target="_blank"
          rel="noopener noreferrer"
        >
          打开公开页
          <IconExternal />
        </a>
      </div>
    </header>
  );
}
