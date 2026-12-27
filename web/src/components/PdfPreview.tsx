/* Bundled PDF.js preview with script execution disabled and zero external CDN requests (FR-12) */
import { useEffect, useRef, useState } from 'react';
import { ChevronLeft, ChevronRight, Download, ZoomIn, ZoomOut } from 'lucide-react';
import * as pdfjsLib from 'pdfjs-dist';
import pdfWorkerUrl from 'pdfjs-dist/build/pdf.worker.min.mjs?url';
import { api } from '../api/client';

pdfjsLib.GlobalWorkerOptions.workerSrc = pdfWorkerUrl;

interface PdfPreviewProps {
  path: string;
  revision?: number;
  downloadUrl: string;
  fileName: string;
}

export function PdfPreview({ path, revision, downloadUrl, fileName }: PdfPreviewProps) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const [pdfDoc, setPdfDoc] = useState<pdfjsLib.PDFDocumentProxy | null>(null);
  const [pageNum, setPageNum] = useState(1);
  const [numPages, setNumPages] = useState(0);
  const [scale, setScale] = useState(1.2);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    const ac = new AbortController();
    let loadingTask: pdfjsLib.PDFDocumentLoadingTask | null = null;

    setLoading(true);
    setError(null);
    setPageNum(1);

    void api
      .getFileContentBuffer({ path, revision, signal: ac.signal })
      .then(async (buf) => {
        if (cancelled) return;
        const initParams = {
          data: new Uint8Array(buf),
          isEvalSupported: false,
          enableScripting: false,
        } as Parameters<typeof pdfjsLib.getDocument>[0];
        loadingTask = pdfjsLib.getDocument(initParams);
        const doc = await loadingTask.promise;
        if (cancelled) {
          await loadingTask.destroy();
          return;
        }
        setPdfDoc(doc);
        setNumPages(doc.numPages);
        setLoading(false);
      })
      .catch((err) => {
        if (cancelled || (err instanceof DOMException && err.name === 'AbortError')) return;
        setError(err instanceof Error ? err.message : 'Could not render PDF document.');
        setLoading(false);
      });

    return () => {
      cancelled = true;
      ac.abort();
      if (loadingTask) {
        void loadingTask.destroy();
      }
    };
  }, [path, revision]);

  useEffect(() => {
    if (!pdfDoc || !canvasRef.current) return;
    let cancelled = false;
    let renderTask: pdfjsLib.RenderTask | null = null;

    void pdfDoc.getPage(pageNum).then((page) => {
      if (cancelled || !canvasRef.current) return;
      const viewport = page.getViewport({ scale });
      const canvas = canvasRef.current;
      const ctx = canvas.getContext('2d');
      if (!ctx) return;

      const dpr = window.devicePixelRatio || 1;
      canvas.width = Math.floor(viewport.width * dpr);
      canvas.height = Math.floor(viewport.height * dpr);
      canvas.style.width = `${Math.floor(viewport.width)}px`;
      canvas.style.height = `${Math.floor(viewport.height)}px`;

      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      renderTask = page.render({ canvasContext: ctx, viewport, canvas });
      return renderTask.promise.catch(() => {
        // ignore cancellation errors on rapid page/zoom changes
      });
    });

    return () => {
      cancelled = true;
      renderTask?.cancel();
    };
  }, [pdfDoc, pageNum, scale]);

  if (loading) {
    return (
      <div className="media-stage" aria-busy="true">
        <p className="mono-num">Rendering PDF preview…</p>
      </div>
    );
  }

  if (error) {
    return (
      <div className="empty-state">
        <h2>Could not preview PDF</h2>
        <p>{error}</p>
        <a href={downloadUrl} download={fileName} className="btn btn-primary">
          <Download size={16} strokeWidth={1.85} aria-hidden="true" />
          Download PDF
        </a>
      </div>
    );
  }

  return (
    <div className="pdf-wrap">
      <div className="pdf-controls">
        <div className="pdf-controls-group">
          <button
            type="button"
            className="btn btn-sm"
            disabled={pageNum <= 1}
            onClick={() => setPageNum((p) => Math.max(1, p - 1))}
            aria-label="Previous page"
          >
            <ChevronLeft size={15} strokeWidth={1.85} aria-hidden="true" />
          </button>
          <span className="mono-num">
            Page {pageNum} of {numPages}
          </span>
          <button
            type="button"
            className="btn btn-sm"
            disabled={pageNum >= numPages}
            onClick={() => setPageNum((p) => Math.min(numPages, p + 1))}
            aria-label="Next page"
          >
            <ChevronRight size={15} strokeWidth={1.85} aria-hidden="true" />
          </button>
        </div>
        <div className="pdf-controls-group">
          <button
            type="button"
            className="btn btn-sm"
            onClick={() => setScale((s) => Math.max(0.6, +(s - 0.2).toFixed(1)))}
            aria-label="Zoom out"
          >
            <ZoomOut size={15} strokeWidth={1.85} aria-hidden="true" />
          </button>
          <span className="mono-num">{Math.round(scale * 100)}%</span>
          <button
            type="button"
            className="btn btn-sm"
            onClick={() => setScale((s) => Math.min(2.4, +(s + 0.2).toFixed(1)))}
            aria-label="Zoom in"
          >
            <ZoomIn size={15} strokeWidth={1.85} aria-hidden="true" />
          </button>
        </div>
      </div>
      <div className="pdf-stage">
        <canvas ref={canvasRef} className="pdf-canvas" aria-label={`PDF page ${pageNum}`} />
      </div>
    </div>
  );
}
