import { useEffect, useRef } from 'react';
import * as echarts from 'echarts/core';
import { LineChart, BarChart, TreemapChart } from 'echarts/charts';
import {
  GridComponent,
  TooltipComponent,
  LegendComponent,
} from 'echarts/components';
import { CanvasRenderer } from 'echarts/renderers';
import type { EChartsCoreOption } from 'echarts/core';
import { useReducedMotion } from 'motion/react';
import { useTheme } from '@/lib/theme';

echarts.use([LineChart, BarChart, TreemapChart, GridComponent, TooltipComponent, LegendComponent, CanvasRenderer]);

interface EChartBoxProps {
  option: EChartsCoreOption;
  height?: number;
  ariaLabel: string;
  className?: string;
  onPointClick?: (params: unknown) => void;
}

export function EChartBox({ option, height = 280, ariaLabel, className, onPointClick }: EChartBoxProps) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const instanceRef = useRef<echarts.ECharts | null>(null);
  const reduced = useReducedMotion();
  const { resolved } = useTheme();

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const chart = echarts.init(el, undefined, { renderer: 'canvas' });
    instanceRef.current = chart;

    const ro = new ResizeObserver(() => {
      chart.resize();
    });
    ro.observe(el);

    return () => {
      ro.disconnect();
      chart.dispose();
      instanceRef.current = null;
    };
  }, []);

  useEffect(() => {
    const chart = instanceRef.current;
    if (!chart) return;
    const merged: EChartsCoreOption = {
      animation: !reduced,
      animationDuration: reduced ? 0 : 320,
      animationEasing: 'cubicOut',
      ...option,
    };
    chart.setOption(merged, true);
  }, [option, reduced, resolved]);

  useEffect(() => {
    const chart = instanceRef.current;
    if (!chart || !onPointClick) return;
    chart.off('click');
    chart.on('click', onPointClick);
    return () => {
      chart.off('click');
    };
  }, [onPointClick]);

  return (
    <div
      ref={containerRef}
      role="img"
      aria-label={ariaLabel}
      style={{ height: `${height}px`, width: '100%' }}
      className={className}
    />
  );
}
