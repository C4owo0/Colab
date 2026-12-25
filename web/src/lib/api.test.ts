import { describe, expect, it } from 'vitest';
import {
	buildMediaQueryString,
	formatBytes,
	formatDuration,
	parseSpriteVtt,
	resolutionLabel
} from './api';

describe('Media Vault frontend helpers', () => {
	it('parses WebVTT sprite #xywh cues accurately', () => {
		const vtt = `WEBVTT

00:00:00.000 --> 00:00:04.000
sprite.webp#xywh=0,0,160,90

00:00:04.000 --> 00:00:08.500
sprite.webp#xywh=160,0,160,90

00:01:02.000 --> 00:01:06.000
sprite.webp#xywh=320,90,160,90
`;
		const cues = parseSpriteVtt(vtt);
		expect(cues).toHaveLength(3);
		expect(cues[0]).toEqual({ startSec: 0, endSec: 4, x: 0, y: 0, w: 160, h: 90 });
		expect(cues[1].endSec).toBeCloseTo(8.5);
		expect(cues[2]).toEqual({ startSec: 62, endSec: 66, x: 320, y: 90, w: 160, h: 90 });
	});

	it('builds filter query strings with include/exclude tags and dates', () => {
		const qs = buildMediaQueryString({
			includeTags: ['4k', 'tifa_lockhart'],
			excludeTags: ['no_audio'],
			kind: 'video',
			createdFrom: '2024-01-01',
			favoritesOnly: true,
			minRating: 4,
			sort: 'created_desc'
		});
		expect(qs).toContain('include_tags=4k%2Ctifa_lockhart');
		expect(qs).toContain('exclude_tags=no_audio');
		expect(qs).toContain('kind=video');
		expect(qs).toContain('created_from=2024-01-01');
		expect(qs).toContain('favorites=true');
		expect(qs).toContain('min_rating=4');
	});

	it('formats duration, bytes, and resolution labels', () => {
		expect(formatDuration(185)).toBe('3:05');
		expect(formatDuration(3665)).toBe('1:01:05');
		expect(formatBytes(1536 * 1024 * 1024)).toBe('1.5 GB');
		expect(resolutionLabel(3840, 2160)).toBe('4K');
		expect(resolutionLabel(1920, 1080)).toBe('1080p');
	});
});
