import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { CodeBlock } from './code-block';
import { InlineText } from './inline-text';

describe('InlineText', () => {
  beforeEach(() => TestBed.configureTestingModule({ providers: [provideRouter([])] }));

  it('renders markup as elements and links safely', async () => {
    const f = TestBed.createComponent(InlineText);
    f.componentRef.setInput('text', 'use `sax` **now**, see [guide](/guide/x) or [gh](https://github.com) <b>no</b>');
    await f.whenStable();
    const el = f.nativeElement as HTMLElement;
    expect(el.querySelector('code')?.textContent).toBe('sax');
    expect(el.querySelector('strong')?.textContent).toBe('now');
    const links = el.querySelectorAll('a');
    expect(links[0].getAttribute('href')).toBe('/guide/x');
    expect(links[0].getAttribute('target')).toBeNull();
    expect(links[1].getAttribute('href')).toBe('https://github.com');
    expect(links[1].getAttribute('rel')).toBe('noopener noreferrer');
    // HTML in content stays text
    expect(el.querySelector('b')).toBeNull();
    expect(el.textContent).toContain('<b>no</b>');
  });
});

describe('CodeBlock', () => {
  it('shows the label and copies the code', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    const f = TestBed.createComponent(CodeBlock);
    f.componentRef.setInput('code', 'sax -ca work');
    f.componentRef.setInput('lang', 'bash');
    await f.whenStable();
    const el = f.nativeElement as HTMLElement;
    expect(el.querySelector('.label')?.textContent).toBe('bash');
    expect(el.querySelector('pre')?.textContent).toBe('sax -ca work');

    el.querySelector('button')!.click();
    await f.whenStable();
    expect(writeText).toHaveBeenCalledWith('sax -ca work');
    expect(el.querySelector('button')?.textContent?.trim()).toBe('Copied');
  });

  it('keeps working when the clipboard refuses', async () => {
    const writeText = vi.fn().mockRejectedValue(new Error('denied'));
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    const f = TestBed.createComponent(CodeBlock);
    f.componentRef.setInput('code', 'x');
    await f.whenStable();
    (f.nativeElement as HTMLElement).querySelector('button')!.click();
    await f.whenStable();
    expect((f.nativeElement as HTMLElement).querySelector('button')?.textContent?.trim()).toBe('Copy');
  });
});
