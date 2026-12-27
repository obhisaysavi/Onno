/* File classification & preview capability rules (FR-12, spec/06-ui-design.md §8.3) */

export type FilePreviewKind =
  | 'markdown'
  | 'code'
  | 'html-svg'
  | 'image'
  | 'audio'
  | 'video'
  | 'pdf'
  | 'binary';

export interface FileTypeInfo {
  kind: FilePreviewKind;
  label: string;
  editable: boolean;
  encoding?: string;
}

const HTML_SVG_EXTS = new Set(['html', 'htm', 'xhtml', 'svg', 'svgz']);
const MARKDOWN_EXTS = new Set(['md', 'markdown', 'mdx']);
const SAFE_IMAGE_EXTS = new Set(['png', 'jpg', 'jpeg', 'webp', 'gif', 'avif']);
const AUDIO_EXTS = new Set(['mp3', 'wav', 'ogg', 'm4a', 'aac', 'flac', 'weba']);
const VIDEO_EXTS = new Set(['mp4', 'webm', 'ogv', 'mov']);
const OFFICE_EXTS = new Set(['docx', 'xlsx', 'pptx', 'doc', 'xls', 'ppt', 'odt', 'ods', 'odp']);

const CODE_EXT_LABELS: Record<string, string> = {
  txt: 'Plain text',
  log: 'Log',
  json: 'JSON',
  jsonl: 'JSONL',
  yaml: 'YAML',
  yml: 'YAML',
  toml: 'TOML',
  xml: 'XML',
  css: 'CSS',
  scss: 'SCSS',
  js: 'JavaScript',
  mjs: 'JavaScript',
  cjs: 'JavaScript',
  jsx: 'JSX',
  ts: 'TypeScript',
  tsx: 'TSX',
  go: 'Go',
  py: 'Python',
  rs: 'Rust',
  sh: 'Shell',
  bash: 'Shell',
  zsh: 'Shell',
  ps1: 'PowerShell',
  sql: 'SQL',
  csv: 'CSV',
  tsv: 'TSV',
  ini: 'INI',
  conf: 'Config',
  cfg: 'Config',
  env: 'Env',
  c: 'C',
  h: 'C Header',
  cpp: 'C++',
  hpp: 'C++ Header',
  java: 'Java',
  kt: 'Kotlin',
  rb: 'Ruby',
  php: 'PHP',
  swift: 'Swift',
  dockerfile: 'Dockerfile',
  makefile: 'Makefile',
  gitignore: 'Ignore file',
  onnoignore: 'Onno ignore',
};

function getExtension(name: string): string {
  const lower = name.toLowerCase();
  if (lower === 'dockerfile' || lower === 'makefile') return lower;
  if (lower === '.onnoignore') return 'onnoignore';
  if (lower === '.gitignore') return 'gitignore';
  const dot = lower.lastIndexOf('.');
  if (dot <= 0 || dot === lower.length - 1) return '';
  return lower.slice(dot + 1);
}

export function classifyFile(name: string, mimeType?: string): FileTypeInfo {
  const ext = getExtension(name);
  const baseMime = (mimeType ?? '').toLowerCase().split(';')[0].trim();

  // FR-12: HTML and SVG are NEVER rendered — always source text only.
  if (
    HTML_SVG_EXTS.has(ext) ||
    baseMime === 'text/html' ||
    baseMime === 'application/xhtml+xml' ||
    baseMime === 'image/svg+xml'
  ) {
    return {
      kind: 'html-svg',
      label: ext === 'svg' || ext === 'svgz' || baseMime === 'image/svg+xml' ? 'SVG source' : 'HTML source',
      editable: ext !== 'svgz',
      encoding: 'UTF-8',
    };
  }

  if (MARKDOWN_EXTS.has(ext) || baseMime === 'text/markdown') {
    return { kind: 'markdown', label: 'Markdown', editable: true, encoding: 'UTF-8' };
  }

  if (ext === 'pdf' || baseMime === 'application/pdf') {
    return { kind: 'pdf', label: 'PDF document', editable: false };
  }

  if (
    SAFE_IMAGE_EXTS.has(ext) ||
    baseMime === 'image/png' ||
    baseMime === 'image/jpeg' ||
    baseMime === 'image/webp' ||
    baseMime === 'image/gif' ||
    baseMime === 'image/avif'
  ) {
    return { kind: 'image', label: ext ? ext.toUpperCase() + ' image' : 'Image', editable: false };
  }

  if (AUDIO_EXTS.has(ext) || baseMime.startsWith('audio/')) {
    return { kind: 'audio', label: ext ? ext.toUpperCase() + ' audio' : 'Audio', editable: false };
  }

  if (VIDEO_EXTS.has(ext) || baseMime.startsWith('video/')) {
    return { kind: 'video', label: ext ? ext.toUpperCase() + ' video' : 'Video', editable: false };
  }

  if (OFFICE_EXTS.has(ext)) {
    return { kind: 'binary', label: `${ext.toUpperCase()} document`, editable: false };
  }

  if (CODE_EXT_LABELS[ext]) {
    return { kind: 'code', label: CODE_EXT_LABELS[ext], editable: true, encoding: 'UTF-8' };
  }

  if (
    baseMime.startsWith('text/') ||
    baseMime === 'application/json' ||
    baseMime === 'application/xml' ||
    baseMime === 'application/javascript'
  ) {
    return { kind: 'code', label: 'Text', editable: true, encoding: 'UTF-8' };
  }

  return {
    kind: 'binary',
    label: ext ? `${ext.toUpperCase()} file` : 'Binary file',
    editable: false,
  };
}
