import { Folder } from 'lucide-react';

export function App() {
  return (
    <main className="shell">
      <div className="sheet">
        <div className="brand">
          <Folder size={20} strokeWidth={1.85} aria-hidden="true" />
          <h1>Onno</h1>
        </div>
        <p>Self-hosted shared drive for machines and AI agents.</p>
      </div>
    </main>
  );
}
