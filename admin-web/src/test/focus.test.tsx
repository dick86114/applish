import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import {
  focusElement,
  focusInitialTarget,
  isElementVisible,
  listFocusable,
  restoreFocus,
  trapTabKey,
} from '../lib/focus';
import { Modal } from '../components/Modal';

function tabEvent(shiftKey = false): KeyboardEvent {
  return new KeyboardEvent('keydown', { key: 'Tab', shiftKey, bubbles: true, cancelable: true });
}

describe('focus helpers', () => {
  it('lists enabled tabbable descendants in DOM order', () => {
    const container = document.createElement('div');
    container.innerHTML = `
      <button id="first">first</button>
      <button id="disabled" disabled>disabled</button>
      <input id="input" />
      <div id="negative" tabindex="-1">negative</div>
      <a id="link" href="#x">link</a>
      <span id="plain">plain</span>
      <textarea id="area"></textarea>
    `;
    document.body.appendChild(container);
    expect(listFocusable(container).map((el) => el.id)).toEqual([
      'first',
      'input',
      'link',
      'area',
    ]);
    expect(listFocusable(null)).toEqual([]);
    container.remove();
  });

  it('focuses the selector target, else first focusable, else the container', () => {
    const container = document.createElement('div');
    container.tabIndex = -1;
    container.innerHTML = `
      <button id="first">first</button>
      <input id="target" />
    `;
    document.body.appendChild(container);

    expect(focusInitialTarget(container, '#target').id).toBe('target');
    expect(document.activeElement?.id).toBe('target');
    expect(focusInitialTarget(container, '#missing').id).toBe('first');
    expect(focusInitialTarget(container).id).toBe('first');

    container.innerHTML = '<span>not focusable</span>';
    expect(focusInitialTarget(container)).toBe(container);
    expect(document.activeElement).toBe(container);
    container.remove();
  });

  it('traps Tab at both ends and handles edge positions', () => {
    const container = document.createElement('div');
    container.tabIndex = -1;
    container.innerHTML = `
      <button id="a">a</button>
      <button id="b">b</button>
      <button id="c">c</button>
    `;
    const outside = document.createElement('button');
    outside.id = 'outside';
    document.body.append(container, outside);
    const a = container.querySelector<HTMLButtonElement>('#a')!;
    const b = container.querySelector<HTMLButtonElement>('#b')!;
    const c = container.querySelector<HTMLButtonElement>('#c')!;

    b.focus();
    const middle = tabEvent();
    expect(trapTabKey(middle, container)).toBe(false);
    expect(middle.defaultPrevented).toBe(false);

    c.focus();
    const forward = tabEvent();
    expect(trapTabKey(forward, container)).toBe(true);
    expect(forward.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(a);

    a.focus();
    const backward = tabEvent(true);
    expect(trapTabKey(backward, container)).toBe(true);
    expect(backward.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(c);

    b.focus();
    const middleBackward = tabEvent(true);
    expect(trapTabKey(middleBackward, container)).toBe(false);

    container.focus();
    const fromContainer = tabEvent();
    expect(trapTabKey(fromContainer, container)).toBe(true);
    expect(document.activeElement).toBe(a);
    container.focus();
    const fromContainerBackward = tabEvent(true);
    expect(trapTabKey(fromContainerBackward, container)).toBe(true);
    expect(document.activeElement).toBe(c);

    outside.focus();
    const fromOutside = tabEvent();
    expect(trapTabKey(fromOutside, container)).toBe(true);
    expect(document.activeElement).toBe(a);

    const nonTab = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true });
    expect(trapTabKey(nonTab, container)).toBe(false);
    expect(nonTab.defaultPrevented).toBe(false);
    container.remove();
    outside.remove();
  });

  it('detects hidden targets and restores focus to a visible fallback', () => {
    const hidden = document.createElement('div');
    hidden.setAttribute('aria-hidden', 'true');
    const hiddenButton = document.createElement('button');
    hidden.appendChild(hiddenButton);
    const fallback = document.createElement('button');
    fallback.className = 'vselect';
    fallback.setAttribute('aria-pressed', 'true');
    document.body.append(hidden, fallback);

    expect(isElementVisible(hiddenButton)).toBe(false);
    expect(isElementVisible(fallback)).toBe(true);
    expect(restoreFocus(hiddenButton)).toBe(fallback);
    expect(fallback).toHaveFocus();

    hidden.remove();
    fallback.remove();
  });

  it('never treats body or html as a valid restore target', () => {
    const fallback = document.createElement('button');
    fallback.className = 'vselect';
    fallback.setAttribute('aria-pressed', 'true');
    document.body.appendChild(fallback);

    expect(focusElement(document.body)).toBe(false);
    expect(focusElement(document.documentElement)).toBe(false);
    expect(restoreFocus(document.body)).toBe(fallback);
    expect(fallback).toHaveFocus();
    expect(restoreFocus(document.documentElement)).toBe(fallback);
    expect(restoreFocus(null)).toBe(fallback);
    fallback.remove();
  });

  it('focuses an empty container and prevents Tab when there is nothing focusable', () => {
    const container = document.createElement('div');
    container.tabIndex = -1;
    document.body.appendChild(container);
    const event = tabEvent();
    expect(trapTabKey(event, container)).toBe(true);
    expect(event.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(container);
    container.remove();
  });
});

describe('Modal', () => {
  it('moves initial focus inside, traps Tab, closes on Escape and restores focus', () => {
    const onClose = vi.fn();
    const trigger = document.createElement('button');
    trigger.textContent = 'open';
    document.body.appendChild(trigger);
    trigger.focus();

    const { rerender, unmount } = render(
      <Modal onClose={onClose} labelledBy="modal-title">
        <h2 id="modal-title">确认</h2>
        <button>取消</button>
        <button>确定</button>
      </Modal>,
    );

    const dialog = screen.getByRole('dialog', { name: '确认' });
    expect(dialog).toHaveAttribute('aria-modal', 'true');
    expect(dialog).toHaveAttribute('tabindex', '-1');
    const cancel = screen.getByRole('button', { name: '取消' });
    const confirm = screen.getByRole('button', { name: '确定' });
    expect(cancel).toHaveFocus();

    confirm.focus();
    fireEvent.keyDown(document, { key: 'Tab' });
    expect(cancel).toHaveFocus();

    fireEvent.keyDown(document, { key: 'Tab', shiftKey: true });
    expect(confirm).toHaveFocus();

    dialog.focus();
    fireEvent.keyDown(document, { key: 'Tab' });
    expect(cancel).toHaveFocus();
    dialog.focus();
    fireEvent.keyDown(document, { key: 'Tab', shiftKey: true });
    expect(confirm).toHaveFocus();

    fireEvent.keyDown(document, { key: 'Escape' });
    expect(onClose).toHaveBeenCalledTimes(1);

    rerender(
      <Modal onClose={onClose} labelledBy="modal-title" busy>
        <h2 id="modal-title">确认</h2>
        <button>取消</button>
        <button>确定</button>
      </Modal>,
    );
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(onClose).toHaveBeenCalledTimes(1);

    unmount();
    expect(trigger).toHaveFocus();
    trigger.remove();
  });

  it('honors initialFocusSelector and closes on backdrop click', () => {
    const onClose = vi.fn();
    const { unmount } = render(
      <Modal onClose={onClose} labelledBy="t" initialFocusSelector="#second">
        <h2 id="t">标题</h2>
        <button>第一</button>
        <button id="second">第二</button>
      </Modal>,
    );
    expect(screen.getByRole('button', { name: '第二' })).toHaveFocus();
    fireEvent.mouseDown(document.querySelector('.overlay')!);
    expect(onClose).toHaveBeenCalledTimes(1);
    unmount();
  });

  it('prevents default on backdrop mousedown so closing restores the opener focus', () => {
    const onClose = vi.fn();
    const trigger = document.createElement('button');
    trigger.textContent = 'open';
    document.body.appendChild(trigger);
    trigger.focus();

    const { unmount } = render(
      <Modal onClose={onClose} labelledBy="backdrop-title">
        <h2 id="backdrop-title">确认</h2>
        <button>取消</button>
      </Modal>,
    );
    const overlay = document.querySelector('.overlay') as HTMLElement;
    const event = new MouseEvent('mousedown', { bubbles: true, cancelable: true });
    overlay.dispatchEvent(event);
    expect(event.defaultPrevented).toBe(true);
    expect(onClose).toHaveBeenCalledTimes(1);

    // The dialog's focus stays in place (the browser default that would move
    // focus to <body> was prevented); cleanup then restores the opener.
    expect(screen.getByRole('button', { name: '取消' })).toHaveFocus();
    expect(document.activeElement).not.toBe(document.body);
    unmount();
    expect(trigger).toHaveFocus();
    trigger.remove();
  });
});
