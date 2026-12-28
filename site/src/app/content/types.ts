/**
 * The guide's content model. Every page is plain data: a list of blocks the
 * guide page renders. Text fields accept a small inline syntax (see
 * inline.ts): `code`, **bold**, *emphasis* and [label](href). Nothing is
 * ever inserted as HTML.
 */

export type Tone = 'note' | 'tip' | 'warn';

export interface HeadingBlock {
  readonly kind: 'h2' | 'h3';
  readonly text: string;
  /** Anchor id; derived from the text when omitted. */
  readonly id?: string;
}

export interface ParagraphBlock {
  readonly kind: 'p';
  readonly text: string;
}

export interface CodeBlock {
  readonly kind: 'code';
  readonly code: string;
  /** Shown above the block: a language or a file name. */
  readonly lang?: string;
  readonly title?: string;
}

export interface ListBlock {
  readonly kind: 'list';
  readonly items: readonly string[];
  readonly ordered?: boolean;
}

export interface TableBlock {
  readonly kind: 'table';
  readonly head: readonly string[];
  readonly rows: readonly (readonly string[])[];
}

export interface CalloutBlock {
  readonly kind: 'callout';
  readonly tone: Tone;
  readonly title?: string;
  readonly text: string;
}

export interface Step {
  readonly title: string;
  readonly text?: string;
  readonly code?: string;
  readonly lang?: string;
}

export interface StepsBlock {
  readonly kind: 'steps';
  readonly items: readonly Step[];
}

export type Block =
  | HeadingBlock
  | ParagraphBlock
  | CodeBlock
  | ListBlock
  | TableBlock
  | CalloutBlock
  | StepsBlock;

export interface Page {
  /** The URL segment: /guide/<slug>. */
  readonly slug: string;
  readonly title: string;
  /** One sentence, shown under the title and in search. */
  readonly summary: string;
  readonly blocks: readonly Block[];
}

export interface NavGroup {
  readonly title: string;
  readonly pages: readonly Page[];
}
