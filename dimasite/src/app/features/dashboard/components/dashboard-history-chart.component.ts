import { ChangeDetectionStrategy, Component, computed, effect, inject, input, signal, untracked } from '@angular/core';
import type { EChartsOption } from 'echarts';
import { LineChart } from 'echarts/charts';
import { AxisPointerComponent, GridComponent, LegendComponent, TooltipComponent } from 'echarts/components';
import * as echarts from 'echarts/core';
import { LegacyGridContainLabel } from 'echarts/features';
import { CanvasRenderer } from 'echarts/renderers';
import { NgxEchartsDirective, provideEchartsCore } from 'ngx-echarts';

import type { DashboardStreamHistoryPoint } from '../../../models/dashboard.model';
import { DashboardChartConfigService } from '../../../services/dashboard-chart-config.service';
import { LanguageService } from '../../../services/language.service';
import { ThemeService } from '../../../services/theme.service';
import { dashboardFormatters, dashboardLocale, formatHours, toUtcDayKey } from '../dashboard-format.util';

echarts.use([
  CanvasRenderer,
  LineChart,
  GridComponent,
  TooltipComponent,
  AxisPointerComponent,
  LegendComponent,
  LegacyGridContainLabel // Preserve the layout of grid.containLabel in ECharts 6.1.
]);

export type DashboardTimeRange = '7d' | '15d' | '30d';

interface DailySeriesBucket {
  bits: number;
  donations: number;
  subs: number;
  hours: number;
  follows: number;
  viewersTotal: number;
  viewersCount: number;
}

/**
 * The dashboard's stream-history chart. ECharts is the heaviest code on the
 * dashboard, so the page loads this component only when the "Stream history"
 * fold is opened. It redraws on theme, language, phone/desktop and range changes.
 */
@Component({
  selector: 'app-dashboard-history-chart',
  imports: [NgxEchartsDirective],
  providers: [provideEchartsCore({ echarts })],
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `<div echarts class="chart" [options]="overviewChartOption()" (chartInit)="onOverviewChartInit($event)"></div>`,
  styles: [`
    :host { display: block; min-width: 0; }
    .chart { width: 100%; height: min(22rem, 52vh); min-height: 16rem; }
  `]
})
export class DashboardHistoryChartComponent {
  private readonly chartConfig = inject(DashboardChartConfigService);
  private readonly languageService = inject(LanguageService);
  private readonly themeService = inject(ThemeService);

  /** Streams already limited to the selected range. */
  readonly streamHistory = input.required<DashboardStreamHistoryPoint[]>();
  readonly selectedTimeRange = input.required<DashboardTimeRange>();
  readonly isMobileViewport = input(false);
  /** Whether the fold around the chart is open: the canvas is resized when it shows again. */
  readonly visible = input(true);

  readonly overviewChartOption = signal<EChartsOption>({});
  private overviewChartInstance: echarts.EChartsType | null = null;
  private activeTooltipDataIndex: number | null = null;
  private readonly formatters = computed(() =>
    dashboardFormatters(dashboardLocale(this.languageService.currentLanguage()))
  );

  constructor() {
    // Tracked on purpose: labels come from translate(), which reads the dictionary
    // signals, so the chart also redraws when a language finishes loading.
    effect(() => {
      this.themeService.isDarkMode();
      this.languageService.currentLanguage();
      this.buildChart(this.streamHistory(), this.selectedTimeRange(), this.isMobileViewport());
    });

    effect(() => {
      if (this.visible()) untracked(() => this.scheduleChartResize());
    });
  }

  onOverviewChartInit(chart: unknown): void {
    const chartInstance = chart as echarts.EChartsType;
    this.overviewChartInstance = chartInstance;
    this.scheduleChartResize();

    chartInstance.on('showTip', (...args: unknown[]) => {
      const [event] = args;
      const dataIndex =
        event && typeof event === 'object' && 'dataIndex' in event
          ? (event as { dataIndex?: unknown }).dataIndex
          : undefined;
      this.activeTooltipDataIndex = typeof dataIndex === 'number' ? dataIndex : null;
    });

    chartInstance.on('hideTip', () => {
      this.activeTooltipDataIndex = null;
    });

    chartInstance.getZr().on('globalout', () => {
      this.activeTooltipDataIndex = null;
    });

    const currentOption = this.overviewChartOption();
    if (Object.keys(currentOption).length > 0) {
      chartInstance.setOption(currentOption, { notMerge: false, lazyUpdate: true });
    }
  }

  private buildChart(history: DashboardStreamHistoryPoint[], range: DashboardTimeRange, isMobile: boolean): void {
    const bucketByDay = new Map<string, DailySeriesBucket>();

    // First, bucket the existing data by day
    for (const point of history) {
      const dayKey = toUtcDayKey(point.date);
      const current = bucketByDay.get(dayKey) ?? {
        bits: 0,
        donations: 0,
        subs: 0,
        hours: 0,
        follows: 0,
        viewersTotal: 0,
        viewersCount: 0
      };

      current.bits += point.bits;
      current.donations += point.donations;
      current.subs += point.subs;
      current.hours += point.hours;
      current.follows += point.follows;
      current.viewersTotal += point.viewers;
      current.viewersCount += 1;

      bucketByDay.set(dayKey, current);
    }

    // Generate all days in the selected range
    const days = range === '7d' ? 7 : range === '15d' ? 15 : 30;
    const allDays = this.buildUtcDayRange(days);

    // Build data arrays with zeros for missing days
    const labels = allDays.map((dayKey) => this.formatChartDate(dayKey));
    const bits = allDays.map((dayKey) => Math.round(bucketByDay.get(dayKey)?.bits ?? 0));
    const subs = allDays.map((dayKey) => Math.round(bucketByDay.get(dayKey)?.subs ?? 0));
    const hours = allDays.map((dayKey) => Number((bucketByDay.get(dayKey)?.hours ?? 0).toFixed(1)));
    const donations = allDays.map((dayKey) => Number((bucketByDay.get(dayKey)?.donations ?? 0).toFixed(2)));
    const avgViewers = allDays.map((dayKey) => {
      const bucket = bucketByDay.get(dayKey);
      if (!bucket || bucket.viewersCount === 0) {
        return 0;
      }

      return Math.round(bucket.viewersTotal / bucket.viewersCount);
    });
    const follows = allDays.map((dayKey) => Math.round(bucketByDay.get(dayKey)?.follows ?? 0));

    const lineBase = this.chartConfig.getLineChartBase();
    const isDark = this.themeService.isDarkMode();
    // On small screens the rotated y-axis names are dropped and replaced by the
    // color chips under the chart, so neither the names nor the tick labels collide.
    const gridLeft = isMobile ? 36 : 78;
    const gridRight = isMobile ? 40 : 98;
    const axisNameGap = 36;
    const chartTop = isMobile ? 56 : 58;
    const chartBottom = isMobile ? 40 : 44;
    const innerAxisOffset = isMobile ? 34 : 58;
    const primaryTickFont = isMobile ? 9 : 10;
    const secondaryTickFont = isMobile ? 8 : 10;
    const lineAxis = lineBase.xAxis as Record<string, unknown>;
    const yAxis = lineBase.yAxis as Record<string, unknown>;
    const t = (key: string) => this.languageService.translate(key);
    const bitsLabel = t('dashboard.charts.series.bits');
    const subsLabel = t('dashboard.charts.series.subs');
    const hoursLabel = t('dashboard.charts.series.hours');
    const donationsLabel = t('dashboard.charts.series.donations');
    const avgViewersLabel = t('dashboard.charts.series.avgViewers');
    const followsLabel = t('dashboard.charts.series.follows');
    const legendLabelBySeries = new Map<string, string>([
      [bitsLabel, isMobile ? 'Bits' : bitsLabel],
      [donationsLabel, isMobile ? 'Don.' : donationsLabel],
      [hoursLabel, isMobile ? 'Hours' : hoursLabel],
      [avgViewersLabel, isMobile ? 'Avg' : avgViewersLabel],
      [followsLabel, isMobile ? 'Follows' : followsLabel],
      [subsLabel, isMobile ? 'Subs' : subsLabel]
    ]);
    const engagementAxisLabel = t('dashboard.charts.axes.engagement');
    const bitsAxisLabel = t('dashboard.charts.axes.bits');
    const hoursAxisLabel = t('dashboard.charts.axes.hours');
    const donationsAxisLabel = t('dashboard.charts.axes.donations');
    const tooltipFormatter = (params: unknown): string => {
      const entries = Array.isArray(params) ? params : [params];
      const rows = entries
        .map((entry) => {
          if (!entry || typeof entry !== 'object') {
            return '';
          }

          const item = entry as {
            axisValueLabel?: unknown;
            seriesName?: unknown;
            marker?: unknown;
            value?: unknown;
          };
          const seriesName = String(item.seriesName || '');
          const numericValue = Number(item.value || 0);
          return `${String(item.marker || '')}${seriesName}: ${this.formatTooltipMetricValue(seriesName, numericValue, {
            donationsLabel,
            hoursLabel
          })}`;
        })
        .filter(Boolean)
        .join('<br/>');

      const first = entries[0] as { axisValueLabel?: unknown } | undefined;
      return [`<strong>${String(first?.axisValueLabel || '')}</strong>`, rows].filter(Boolean).join('<br/>');
    };

    const nextOption: EChartsOption = {
      ...lineBase,
      grid: {
        ...(lineBase.grid as Record<string, unknown>),
        top: chartTop,
        left: gridLeft,
        right: gridRight,
        bottom: chartBottom,
        containLabel: true
      },
      legend: {
        type: isMobile ? 'plain' : 'scroll',
        top: 4,
        left: 0,
        right: 0,
        itemWidth: isMobile ? 8 : 11,
        itemHeight: isMobile ? 8 : 11,
        pageIconSize: isMobile ? 10 : 12,
        itemGap: isMobile ? 12 : 18,
        textStyle: {
          color: isDark ? '#d8ebff' : '#174069',
          fontSize: isMobile ? 9 : 11,
          fontWeight: 600
        },
        formatter: (name: string) => legendLabelBySeries.get(name) ?? name,
        data: [bitsLabel, donationsLabel, hoursLabel, avgViewersLabel, followsLabel, subsLabel]
      },
      tooltip: {
        ...(lineBase.tooltip as Record<string, unknown>),
        trigger: 'axis',
        confine: true,
        formatter: tooltipFormatter,
        backgroundColor: isDark ? 'rgba(8, 16, 30, 0.94)' : 'rgba(255, 255, 255, 0.96)',
        borderColor: isDark ? 'rgba(35, 213, 255, 0.65)' : 'rgba(33, 132, 255, 0.42)',
        borderWidth: 1,
        position: this.getTooltipPosition,
        textStyle: {
          color: isDark ? '#e8f6ff' : '#15395f'
        }
      },
      xAxis: {
        ...lineAxis,
        axisLabel: {
          color: isDark ? '#8fb0d5' : '#325f89',
          fontSize: isMobile ? 10 : 11,
          margin: isMobile ? 10 : 12,
          hideOverlap: true
        },
        boundaryGap: false,
        axisLine: {
          lineStyle: {
            color: isDark ? 'rgba(90, 138, 184, 0.35)' : 'rgba(34, 84, 130, 0.25)'
          }
        },
        data: labels
      },
      yAxis: [
        {
          ...yAxis,
          type: 'value',
          position: 'left',
          scale: true,
          minInterval: 1,
          name: isMobile ? '' : engagementAxisLabel,
          nameGap: axisNameGap,
          nameRotate: 90,
          nameLocation: 'middle',
          nameTextStyle: {
            color: isDark ? '#8fb0d5' : '#325f89',
            fontSize: 10,
            fontWeight: 700
          },
          axisLabel: {
            color: isDark ? '#8fb0d5' : '#325f89',
            fontSize: primaryTickFont,
            formatter: (value: number) => this.formatCompactNumber(value)
          },
          splitLine: {
            lineStyle: {
              color: isDark ? 'rgba(90, 138, 184, 0.16)' : 'rgba(34, 84, 130, 0.12)',
              type: 'dashed'
            }
          }
        },
        {
          ...yAxis,
          type: 'value',
          position: 'right',
          scale: true,
          minInterval: 1,
          name: isMobile ? '' : bitsAxisLabel,
          nameGap: axisNameGap,
          nameRotate: -90,
          nameLocation: 'middle',
          nameTextStyle: {
            color: '#ffd166',
            fontSize: 10,
            fontWeight: 700
          },
          axisLabel: {
            color: '#ffd166',
            fontSize: primaryTickFont,
            formatter: (value: number) => this.formatCompactNumber(value)
          },
          splitLine: { show: false }
        },
        {
          ...yAxis,
          type: 'value',
          position: 'left',
          offset: innerAxisOffset,
          scale: true,
          name: isMobile ? '' : hoursAxisLabel,
          nameGap: axisNameGap,
          nameRotate: 90,
          nameLocation: 'middle',
          nameTextStyle: {
            color: '#7c3aed',
            fontSize: 10,
            fontWeight: 700
          },
          axisLabel: {
            color: '#7c3aed',
            fontSize: secondaryTickFont,
            formatter: (value: number) => this.formatHourAxisLabel(value)
          },
          splitLine: { show: false }
        },
        {
          ...yAxis,
          type: 'value',
          position: 'right',
          offset: innerAxisOffset,
          scale: true,
          name: isMobile ? '' : donationsAxisLabel,
          nameGap: axisNameGap,
          nameRotate: -90,
          nameLocation: 'middle',
          nameTextStyle: {
            color: '#ff5cf2',
            fontSize: 10,
            fontWeight: 700
          },
          axisLabel: {
            color: '#ff5cf2',
            fontSize: secondaryTickFont,
            formatter: (value: number) => this.formatCompactCurrency(value)
          },
          splitLine: { show: false }
        }
      ],
      series: [
        {
          name: bitsLabel,
          type: 'line',
          smooth: true,
          symbol: 'none',
          yAxisIndex: 1,
          data: bits,
          lineStyle: { width: 2.5, color: '#f59e0b' }
        },
        {
          name: donationsLabel,
          type: 'line',
          smooth: true,
          symbol: 'none',
          yAxisIndex: 3,
          data: donations,
          lineStyle: { width: 2.5, color: '#ec4899' }
        },
        {
          name: subsLabel,
          type: 'line',
          smooth: true,
          symbol: 'none',
          yAxisIndex: 0,
          data: subs,
          lineStyle: { width: 2.5, color: '#22c55e' }
        },
        {
          name: hoursLabel,
          type: 'line',
          smooth: true,
          symbol: 'none',
          yAxisIndex: 2,
          data: hours,
          lineStyle: { width: 2.5, color: '#7c3aed' }
        },
        {
          name: avgViewersLabel,
          type: 'line',
          smooth: true,
          symbol: 'none',
          yAxisIndex: 0,
          data: avgViewers,
          lineStyle: { width: 2.5, color: '#8b5cf6' }
        },
        {
          name: followsLabel,
          type: 'line',
          smooth: true,
          symbol: 'none',
          yAxisIndex: 0,
          data: follows,
          lineStyle: { width: 2.5, color: '#a78bfa' }
        }
      ]
    };

    if (!this.overviewChartInstance) {
      this.overviewChartOption.set(nextOption);
      return;
    }

    const tooltipIndex = this.activeTooltipDataIndex;
    this.overviewChartInstance.setOption(nextOption, { notMerge: false, lazyUpdate: true });
    this.scheduleChartResize();

    if (tooltipIndex !== null && labels.length > 0) {
      const nextIndex = Math.min(Math.max(tooltipIndex, 0), labels.length - 1);
      setTimeout(() => {
        this.overviewChartInstance?.dispatchAction({
          type: 'showTip',
          seriesIndex: 0,
          dataIndex: nextIndex
        });
      }, 0);
    }
  }

  private readonly getTooltipPosition = (
    point: number[],
    _params: unknown,
    _dom: unknown,
    _rect: unknown,
    size: { contentSize: number[]; viewSize: number[] }
  ): [number, number] => {
    const [pointX, pointY] = point;
    const [contentWidth, contentHeight] = size.contentSize;
    const [viewWidth, viewHeight] = size.viewSize;
    const padding = 12;
    const gap = viewWidth <= 720 ? 10 : 16;
    const isMobile = viewWidth <= 720;

    let x = isMobile ? pointX - contentWidth * 0.5 : pointX - contentWidth / 2;
    x = Math.min(Math.max(padding, x), Math.max(padding, viewWidth - contentWidth - padding));

    let y = pointY - contentHeight - gap;
    const belowY = pointY + gap;
    const canFitAbove = y >= padding;
    const canFitBelow = belowY + contentHeight <= viewHeight - padding;

    if (!canFitAbove && canFitBelow) {
      y = belowY;
    } else if (!canFitAbove && !canFitBelow) {
      const availableAbove = pointY - padding;
      const availableBelow = viewHeight - pointY - padding;
      y = availableAbove >= availableBelow
        ? Math.max(padding, pointY - contentHeight - gap)
        : Math.min(viewHeight - contentHeight - padding, belowY);
    }

    y = Math.min(Math.max(padding, y), Math.max(padding, viewHeight - contentHeight - padding));

    return [Math.round(x), Math.round(y)];
  };

  private formatChartDate(value: string): string {
    const date = this.parseUtcDayKey(value);
    if (Number.isNaN(date.getTime())) {
      return value;
    }

    return this.formatters().chartDate.format(date);
  }

  private buildUtcDayRange(days: number): string[] {
    const allDays: string[] = [];
    const today = new Date();
    const utcCursor = new Date(Date.UTC(today.getUTCFullYear(), today.getUTCMonth(), today.getUTCDate()));

    for (let i = days - 1; i >= 0; i--) {
      const date = new Date(utcCursor);
      date.setUTCDate(utcCursor.getUTCDate() - i);
      allDays.push(toUtcDayKey(date.toISOString()));
    }

    return allDays;
  }

  private parseUtcDayKey(value: string): Date {
    const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
    if (!match) {
      return new Date(value);
    }

    const [, year, month, day] = match;
    return new Date(Date.UTC(Number(year), Number(month) - 1, Number(day)));
  }

  private scheduleChartResize(): void {
    if (!this.overviewChartInstance) {
      return;
    }

    if (typeof window === 'undefined') {
      this.overviewChartInstance.resize();
      return;
    }

    window.requestAnimationFrame(() => {
      this.overviewChartInstance?.resize();
    });
  }

  private formatNumber(value: number): string {
    return this.formatters().number.format(Math.max(0, Math.round(value)));
  }

  private formatCompactNumber(value: number): string {
    return this.formatters().compactNumber.format(Math.max(0, Number(value || 0)));
  }

  private formatCompactCurrency(value: number): string {
    return this.formatters().compactCurrency.format(Math.max(0, Number(value || 0)));
  }

  private formatHourAxisLabel(value: number): string {
    const safeValue = Math.max(0, Number(value || 0));
    if (safeValue >= 10) {
      return `${Math.round(safeValue)}h`;
    }

    return `${safeValue.toFixed(safeValue % 1 === 0 ? 0 : 1)}h`;
  }

  private formatTooltipMetricValue(
    seriesName: string,
    value: number,
    labels: { donationsLabel: string; hoursLabel: string }
  ): string {
    if (seriesName === labels.donationsLabel) {
      return this.formatters().currency.format(Math.max(0, value));
    }

    if (seriesName === labels.hoursLabel) {
      return formatHours(value);
    }

    return this.formatNumber(value);
  }
}
