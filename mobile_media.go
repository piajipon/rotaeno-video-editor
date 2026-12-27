//go:build android || ios

package main

// 本文件是手机端（Android / iOS）的媒体层：用 cgo 在进程内调 libav*（静态库），
// 替代桌面上 os/exec 调 ffmpeg / ffprobe 命令行的做法。
// 库（include/ + lib/*.a）放在仓库 mobile/ffmpeg/ 下，Android / iOS 的 workflow 会解出来，
// 并通过 CGO_CFLAGS / CGO_LDFLAGS 把路径和链接库告诉我们。

/*
#cgo CFLAGS: -Wno-deprecated-declarations
#include <libavformat/avformat.h>
#include <libavcodec/avcodec.h>
#include <libavutil/avutil.h>
#include <libavutil/imgutils.h>
#include <libavutil/opt.h>
#include <libavutil/channel_layout.h>
#include <libavutil/display.h>
#include <libavutil/mastering_display_metadata.h>
#include <libswscale/swscale.h>
#include <libswresample/swresample.h>
#include <libavfilter/avfilter.h>
#include <libavfilter/buffersrc.h>
#include <libavfilter/buffersink.h>
#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#include <math.h>

typedef struct {
    int width, height, rotation;
    double fps, duration;
    long long nb_frames;
    int has_audio;
    int hdr;            // 0 无，1 PQ，2 HLG
    int max_cll;
    double max_luminance;
} RProbe;

static int r_probe(const char *path, RProbe *out) {
    AVFormatContext *fmt = NULL;
    if (avformat_open_input(&fmt, path, NULL, NULL) < 0) return -1;
    if (avformat_find_stream_info(fmt, NULL) < 0) { avformat_close_input(&fmt); return -1; }
    memset(out, 0, sizeof(*out));
    out->duration = fmt->duration != AV_NOPTS_VALUE ? (double)fmt->duration / AV_TIME_BASE : 0;
    for (unsigned i = 0; i < fmt->nb_streams; i++) {
        AVStream *st = fmt->streams[i];
        AVCodecParameters *par = st->codecpar;
        if (par->codec_type == AVMEDIA_TYPE_AUDIO) out->has_audio = 1;
        if (par->codec_type != AVMEDIA_TYPE_VIDEO || out->width) continue;
        out->width = par->width;
        out->height = par->height;
        out->nb_frames = st->nb_frames;
        double fps = av_q2d(st->avg_frame_rate);
        if (fps <= 0) fps = av_q2d(st->r_frame_rate);
        out->fps = fps;
        if (st->duration != AV_NOPTS_VALUE) {
            double d = st->duration * av_q2d(st->time_base);
            if (d > 0) out->duration = d;
        }
        const AVPacketSideData *sd = av_packet_side_data_get(par->coded_side_data, par->nb_coded_side_data, AV_PKT_DATA_DISPLAYMATRIX);
        if (sd && sd->size >= 9 * 4) {
            double th = av_display_rotation_get((const int32_t *)sd->data);
            if (!isnan(th)) {
                int r = (int)(th + (th < 0 ? -0.5 : 0.5));
                r = ((r % 360) + 360) % 360;
                out->rotation = r;
            }
        }
        if (par->color_trc == AVCOL_TRC_SMPTE2084) out->hdr = 1;
        else if (par->color_trc == AVCOL_TRC_ARIB_STD_B67) out->hdr = 2;
        sd = av_packet_side_data_get(par->coded_side_data, par->nb_coded_side_data, AV_PKT_DATA_CONTENT_LIGHT_LEVEL);
        if (sd && sd->size >= (int)sizeof(AVContentLightMetadata)) {
            out->max_cll = (int)((AVContentLightMetadata *)sd->data)->MaxCLL;
        }
        sd = av_packet_side_data_get(par->coded_side_data, par->nb_coded_side_data, AV_PKT_DATA_MASTERING_DISPLAY_METADATA);
        if (sd && sd->size >= (int)sizeof(AVMasteringDisplayMetadata)) {
            AVMasteringDisplayMetadata *md = (AVMasteringDisplayMetadata *)sd->data;
            // av_q2d 得到的就是 cd/m^2（ffprobe JSON 里的 max_luminance 也是同一个分数，
            // 桌面 probeVideo 用 parseRational 直接解析），不要再乘 10000
            if (md->has_luminance) out->max_luminance = av_q2d(md->max_luminance);
        }
    }
    avformat_close_input(&fmt);
    return 0;
}

// packet 的 pts（秒）+ 是否被 edit list 标成不显示（flags 的 D）
static int r_packet_times(const char *path, double **out_times, int **out_discard, int *out_count) {
    AVFormatContext *fmt = NULL;
    if (avformat_open_input(&fmt, path, NULL, NULL) < 0) return -1;
    if (avformat_find_stream_info(fmt, NULL) < 0) { avformat_close_input(&fmt); return -1; }
    int idx = av_find_best_stream(fmt, AVMEDIA_TYPE_VIDEO, -1, -1, NULL, 0);
    if (idx < 0) { avformat_close_input(&fmt); return -1; }
    AVStream *st = fmt->streams[idx];
    int cap = 4096, n = 0;
    double *times = malloc(sizeof(double) * cap);
    int *discard = malloc(sizeof(int) * cap);
    AVPacket *pkt = av_packet_alloc();
    while (av_read_frame(fmt, pkt) >= 0) {
        if (pkt->stream_index == idx) {
            if (n == cap) {
                cap *= 2;
                times = realloc(times, sizeof(double) * cap);
                discard = realloc(discard, sizeof(int) * cap);
            }
            int64_t pts = pkt->pts != AV_NOPTS_VALUE ? pkt->pts : pkt->dts;
            times[n] = pts * av_q2d(st->time_base);
            discard[n] = (pkt->flags & AV_PKT_FLAG_DISCARD) ? 1 : 0;
            n++;
        }
        av_packet_unref(pkt);
    }
    av_packet_free(&pkt);
    avformat_close_input(&fmt);
    *out_times = times;
    *out_discard = discard;
    *out_count = n;
    return 0;
}

// 逐帧解码拿真实显示时间（packet 数量对不上时的兜底）
static int r_frame_times(const char *path, double **out, int *out_count) {
    AVFormatContext *fmt = NULL;
    AVCodecContext *dec = NULL;
    AVFrame *frame = NULL;
    AVPacket *pkt = NULL;
    double *times = NULL;
    int n = 0, cap = 0, ret = -1;
    if (avformat_open_input(&fmt, path, NULL, NULL) < 0) goto done;
    if (avformat_find_stream_info(fmt, NULL) < 0) goto done;
    int idx = av_find_best_stream(fmt, AVMEDIA_TYPE_VIDEO, -1, -1, NULL, 0);
    if (idx < 0) goto done;
    AVStream *st = fmt->streams[idx];
    const AVCodec *codec = avcodec_find_decoder(st->codecpar->codec_id);
    if (!codec) goto done;
    dec = avcodec_alloc_context3(codec);
    avcodec_parameters_to_context(dec, st->codecpar);
    if (avcodec_open2(dec, codec, NULL) < 0) goto done;
    frame = av_frame_alloc();
    pkt = av_packet_alloc();
    for (;;) {
        int r = avcodec_receive_frame(dec, frame);
        if (r == 0) {
            int64_t pts = frame->best_effort_timestamp;
            if (n == cap) { cap = cap ? cap * 2 : 1024; times = realloc(times, sizeof(double) * cap); }
            times[n++] = pts != AV_NOPTS_VALUE ? pts * av_q2d(st->time_base) : 0;
            av_frame_unref(frame);
            continue;
        }
        if (r == AVERROR_EOF) break;
        if (r != AVERROR(EAGAIN)) goto done;
        int got = 0;
        while (!got) {
            int rr = av_read_frame(fmt, pkt);
            if (rr < 0) { avcodec_send_packet(dec, NULL); got = 1; break; }
            if (pkt->stream_index == idx) { avcodec_send_packet(dec, pkt); got = 1; }
            av_packet_unref(pkt);
        }
    }
    ret = 0;
done:
    if (pkt) av_packet_free(&pkt);
    if (frame) av_frame_free(&frame);
    if (dec) avcodec_free_context(&dec);
    if (fmt) avformat_close_input(&fmt);
    if (ret == 0) { *out = times; *out_count = n; } else free(times);
    return ret;
}

// 顺序解码成 RGBA（按给定尺寸做 swscale），供 FrameReader / 单帧取图共用
typedef struct {
    AVFormatContext *fmt;
    AVCodecContext *dec;
    AVStream *st;
    struct SwsContext *sws;
    AVFrame *frame;
    AVPacket *pkt;
    AVFilterGraph *graph;
    AVFilterContext *fsrc;
    AVFilterContext *fsink;
    AVFrame *fframe;
    AVRational filter_tb;
    int out_w, out_h;
    int64_t skip_until;
    int have_skip;
    int demux_eof;
    int has_filter;
    int filter_eof;
    double last_pts;
} RReader;

// 给 RReader 挂一个 libavfilter 滤镜图（手机端目前用来做 HDR 还原：zscale + tonemap）。
// 建不起来（比如静态库里没编 zscale）时返回 -1，调用方会退回不转换。
static int r_reader_setup_filter(RReader *r, const char *filter) {
    AVFilterGraph *g = avfilter_graph_alloc();
    if (!g) return -1;
    char args[512];
    int sar_num = r->dec->sample_aspect_ratio.num;
    int sar_den = r->dec->sample_aspect_ratio.den;
    if (sar_num <= 0 || sar_den <= 0) { sar_num = 1; sar_den = 1; }
    snprintf(args, sizeof(args), "video_size=%dx%d:pix_fmt=%d:time_base=%d/%d:pixel_aspect=%d/%d",
             r->dec->width, r->dec->height, r->dec->pix_fmt,
             r->st->time_base.num, r->st->time_base.den, sar_num, sar_den);
    if (avfilter_graph_create_filter(&r->fsrc, avfilter_get_by_name("buffer"), "in", args, NULL, g) < 0) goto fail;
    if (avfilter_graph_create_filter(&r->fsink, avfilter_get_by_name("buffersink"), "out", NULL, NULL, g) < 0) goto fail;
    AVFilterInOut *inputs = avfilter_inout_alloc();
    AVFilterInOut *outputs = avfilter_inout_alloc();
    if (!inputs || !outputs) {
        avfilter_inout_free(&inputs);
        avfilter_inout_free(&outputs);
        goto fail;
    }
    outputs->name = av_strdup("in");
    outputs->filter_ctx = r->fsrc;
    outputs->pad_idx = 0;
    outputs->next = NULL;
    inputs->name = av_strdup("out");
    inputs->filter_ctx = r->fsink;
    inputs->pad_idx = 0;
    inputs->next = NULL;
    int ret = avfilter_graph_parse_ptr(g, filter, &inputs, &outputs, NULL);
    avfilter_inout_free(&inputs);
    avfilter_inout_free(&outputs);
    if (ret < 0) goto fail;
    if (avfilter_graph_config(g, NULL) < 0) goto fail;
    r->graph = g;
    r->filter_tb = av_buffersink_get_time_base(r->fsink);
    r->fframe = av_frame_alloc();
    if (!r->fframe) goto fail;
    return 0;
fail:
    if (r->fframe) av_frame_free(&r->fframe);
    avfilter_graph_free(&g);
    r->graph = NULL;
    r->fsrc = NULL;
    r->fsink = NULL;
    return -1;
}

static RReader *r_reader_open(const char *path, int out_w, int out_h, const char *filter) {
    RReader *r = calloc(1, sizeof(RReader));
    r->out_w = out_w;
    r->out_h = out_h;
    r->skip_until = INT64_MIN;
    if (avformat_open_input(&r->fmt, path, NULL, NULL) < 0) goto fail;
    if (avformat_find_stream_info(r->fmt, NULL) < 0) goto fail;
    int idx = av_find_best_stream(r->fmt, AVMEDIA_TYPE_VIDEO, -1, -1, NULL, 0);
    if (idx < 0) goto fail;
    r->st = r->fmt->streams[idx];
    const AVCodec *codec = avcodec_find_decoder(r->st->codecpar->codec_id);
    if (!codec) goto fail;
    r->dec = avcodec_alloc_context3(codec);
    if (!r->dec) goto fail;
    avcodec_parameters_to_context(r->dec, r->st->codecpar);
    if (avcodec_open2(r->dec, codec, NULL) < 0) goto fail;
    if (filter && filter[0]) {
        if (r_reader_setup_filter(r, filter) == 0) {
            r->has_filter = 1;
        } else {
            avfilter_graph_free(&r->graph);
            r->graph = NULL;
            r->fsrc = NULL;
            r->fsink = NULL;
        }
    }
    int sw = r->dec->width, sh = r->dec->height;
    enum AVPixelFormat spix = r->dec->pix_fmt;
    if (r->has_filter) {
        sw = av_buffersink_get_w(r->fsink);
        sh = av_buffersink_get_h(r->fsink);
        spix = (enum AVPixelFormat)av_buffersink_get_format(r->fsink);
    }
    r->sws = sws_getContext(sw, sh, spix, out_w, out_h, AV_PIX_FMT_RGBA, SWS_BILINEAR, NULL, NULL, NULL);
    if (!r->sws) goto fail;
    r->frame = av_frame_alloc();
    r->pkt = av_packet_alloc();
    return r;
fail:
    if (r->pkt) av_packet_free(&r->pkt);
    if (r->frame) av_frame_free(&r->frame);
    if (r->fframe) av_frame_free(&r->fframe);
    avfilter_graph_free(&r->graph);
    if (r->dec) avcodec_free_context(&r->dec);
    if (r->fmt) avformat_close_input(&r->fmt);
    free(r);
    return NULL;
}

static void r_reader_close(RReader *r) {
    if (!r) return;
    if (r->pkt) av_packet_free(&r->pkt);
    if (r->frame) av_frame_free(&r->frame);
    if (r->fframe) av_frame_free(&r->fframe);
    avfilter_graph_free(&r->graph);
    if (r->sws) sws_freeContext(r->sws);
    if (r->dec) avcodec_free_context(&r->dec);
    if (r->fmt) avformat_close_input(&r->fmt);
    free(r);
}

// 跳到秒数 seconds（和 ffmpeg 的输入 -ss 一样：往前找关键帧，再丢掉目标之前的帧）
static int r_reader_seek(RReader *r, double seconds) {
    int64_t ts = (int64_t)(seconds / av_q2d(r->st->time_base));
    if (av_seek_frame(r->fmt, r->st->index, ts, AVSEEK_FLAG_BACKWARD) < 0) return -1;
    avcodec_flush_buffers(r->dec);
    r->skip_until = ts;
    r->have_skip = 1;
    r->demux_eof = 0;
    r->last_pts = 0;
    return 0;
}

// 读下一帧到 dst（RGBA，out_w*out_h*4 字节）。返回 1 成功，0 结束，-1 出错
static int r_reader_next(RReader *r, unsigned char *dst) {
    uint8_t *dst_data[1] = {dst};
    int dst_linesize[1] = {r->out_w * 4};
    for (;;) {
        if (r->has_filter) {
            int fr = av_buffersink_get_frame(r->fsink, r->fframe);
            if (fr >= 0) {
                sws_scale(r->sws, (const uint8_t * const *)r->fframe->data, r->fframe->linesize, 0, r->fframe->height, dst_data, dst_linesize);
                int64_t fpts = r->fframe->best_effort_timestamp;
                if (fpts == AV_NOPTS_VALUE) fpts = r->fframe->pts;
                if (fpts != AV_NOPTS_VALUE) r->last_pts = fpts * av_q2d(r->filter_tb);
                av_frame_unref(r->fframe);
                return 1;
            }
            if (fr == AVERROR_EOF) return 0;
            if (fr != AVERROR(EAGAIN)) return -1;
            if (r->filter_eof) return 0;
        }
        int ret = avcodec_receive_frame(r->dec, r->frame);
        if (ret == 0) {
            int64_t pts = r->frame->best_effort_timestamp;
            if (pts == AV_NOPTS_VALUE) pts = r->frame->pts;
            if (r->have_skip) {
                if (pts != AV_NOPTS_VALUE && pts < r->skip_until) {
                    av_frame_unref(r->frame);
                    continue;
                }
                r->have_skip = 0;
            }
            if (r->has_filter) {
                int ar = av_buffersrc_add_frame_flags(r->fsrc, r->frame, AV_BUFFERSRC_FLAG_KEEP_REF | AV_BUFFERSRC_FLAG_PUSH);
                av_frame_unref(r->frame);
                if (ar < 0) return -1;
                continue;
            }
            sws_scale(r->sws, (const uint8_t * const *)r->frame->data, r->frame->linesize, 0, r->frame->height, dst_data, dst_linesize);
            r->last_pts = pts != AV_NOPTS_VALUE ? pts * av_q2d(r->st->time_base) : 0;
            av_frame_unref(r->frame);
            return 1;
        }
        if (ret == AVERROR_EOF) {
            if (r->has_filter) {
                if (!r->filter_eof) {
                    if (av_buffersrc_add_frame_flags(r->fsrc, NULL, AV_BUFFERSRC_FLAG_PUSH) < 0) return -1;
                    r->filter_eof = 1;
                    continue;
                }
                return 0;
            }
            return 0;
        }
        if (ret != AVERROR(EAGAIN)) return -1;
        if (r->demux_eof) return 0;
        int got = 0;
        while (!got) {
            int rr = av_read_frame(r->fmt, r->pkt);
            if (rr < 0) {
                avcodec_send_packet(r->dec, NULL);
                r->demux_eof = 1;
                got = 1;
                break;
            }
            if (r->pkt->stream_index == r->st->index) {
                avcodec_send_packet(r->dec, r->pkt);
                got = 1;
            }
            av_packet_unref(r->pkt);
        }
    }
}

static double r_reader_pts(RReader *r) { return r->last_pts; }

// 确保音频输出缓冲能再容纳 frames 个「每声道样本」（交错存放，int16 元素总数是 frames * channels）
static int r_audio_reserve(int16_t **buf, int *cap, int frames, int channels) {
    long long need = (long long)frames * channels;
    if (need <= *cap) return 0;
    int newcap = (int)need + 44100 * channels;
    int16_t *nb = realloc(*buf, sizeof(int16_t) * newcap);
    if (!nb) return -1;
    *buf = nb;
    *cap = newcap;
    return 0;
}

// 解一段音频成 s16le（channels=1 单声道给音频可视化，channels=2 立体声给混音），返回每声道样本数，-1 出错
static int r_decode_audio(const char *path, int16_t **out, int channels) {
    AVFormatContext *fmt = NULL;
    AVCodecContext *dec = NULL;
    SwrContext *swr = NULL;
    AVFrame *frame = NULL;
    AVPacket *pkt = NULL;
    int16_t *buf = NULL;
    int n = 0, cap = 0, ret = -1;
    if (avformat_open_input(&fmt, path, NULL, NULL) < 0) goto done;
    if (avformat_find_stream_info(fmt, NULL) < 0) goto done;
    int idx = av_find_best_stream(fmt, AVMEDIA_TYPE_AUDIO, -1, -1, NULL, 0);
    if (idx < 0) goto done;
    AVStream *st = fmt->streams[idx];
    const AVCodec *codec = avcodec_find_decoder(st->codecpar->codec_id);
    if (!codec) goto done;
    dec = avcodec_alloc_context3(codec);
    avcodec_parameters_to_context(dec, st->codecpar);
    if (avcodec_open2(dec, codec, NULL) < 0) goto done;
    AVChannelLayout out_layout;
    av_channel_layout_default(&out_layout, channels);
    if (swr_alloc_set_opts2(&swr, &out_layout, AV_SAMPLE_FMT_S16, 44100, &dec->ch_layout, dec->sample_fmt, dec->sample_rate, 0, NULL) < 0) goto done;
    if (swr_init(swr) < 0) goto done;
    frame = av_frame_alloc();
    pkt = av_packet_alloc();
    for (;;) {
        int r = avcodec_receive_frame(dec, frame);
        if (r == 0) {
            int want = swr_get_out_samples(swr, frame->nb_samples);
            if (want < 0) goto done;
            // 注意 n 和 want 都是「每声道样本数」，缓冲容量（和 cap）是 int16 元素数，要乘声道数
            if (r_audio_reserve(&buf, &cap, n + want, channels) < 0) goto done;
            uint8_t *outp[1] = {(uint8_t *)(buf + n * channels)};
            int got = swr_convert(swr, outp, want, (const uint8_t **)frame->extended_data, frame->nb_samples);
            if (got < 0) goto done;
            if (got > 0) n += got;
            av_frame_unref(frame);
            continue;
        }
        if (r == AVERROR_EOF) break;
        if (r != AVERROR(EAGAIN)) goto done;
        int gotpkt = 0;
        while (!gotpkt) {
            int rr = av_read_frame(fmt, pkt);
            if (rr < 0) { avcodec_send_packet(dec, NULL); gotpkt = 1; break; }
            if (pkt->stream_index == idx) { avcodec_send_packet(dec, pkt); gotpkt = 1; }
            av_packet_unref(pkt);
        }
    }
    // 解码结束后把重采样器里残留的延迟样本倒出来（输入采样率和 44100 不同时会有）
    for (;;) {
        int want = 4096;
        if (r_audio_reserve(&buf, &cap, n + want, channels) < 0) goto done;
        uint8_t *outp[1] = {(uint8_t *)(buf + n * channels)};
        int got = swr_convert(swr, outp, want, NULL, 0);
        if (got <= 0) break;
        n += got;
    }
    ret = n;
done:
    if (pkt) av_packet_free(&pkt);
    if (frame) av_frame_free(&frame);
    if (swr) swr_free(&swr);
    if (dec) avcodec_free_context(&dec);
    if (fmt) avformat_close_input(&fmt);
    if (ret < 0) { free(buf); *out = NULL; } else *out = buf;
    return ret;
}

// ---------------- 编码器：RGBA 帧 + 可选 PCM 音频 -> MP4 ----------------
typedef struct {
    AVFormatContext *ofmt;
    AVCodecContext *vctx;
    AVStream *vst;
    AVCodecContext *actx;
    AVStream *ast;
    struct SwsContext *sws;
    AVFrame *vframe;
    AVFrame *aframe;
    SwrContext *aswr;
    AVPacket *pkt;
    int width, height;
    int64_t vpts;
    int64_t apts;
    double fps;
    int a_frame_size;
} REncoder;

static int r_enc_drain(REncoder *e, AVCodecContext *ctx, AVStream *st) {
    int ret;
    while ((ret = avcodec_receive_packet(ctx, e->pkt)) == 0) {
        e->pkt->stream_index = st->index;
        av_packet_rescale_ts(e->pkt, ctx->time_base, st->time_base);
        ret = av_interleaved_write_frame(e->ofmt, e->pkt);
        if (ret < 0) return ret;
    }
    return (ret == AVERROR(EAGAIN) || ret == AVERROR_EOF) ? 0 : ret;
}

static int r_encoder_audio_init(REncoder *e, int rate, int channels);

static REncoder *r_encoder_open(const char *path, int width, int height, double fps, int audio_rate, int audio_channels, char *err, int errlen) {
    REncoder *e = calloc(1, sizeof(REncoder));
    e->width = width;
    e->height = height;
    e->fps = fps;
    if (avformat_alloc_output_context2(&e->ofmt, NULL, "mp4", path) < 0 || !e->ofmt) {
        snprintf(err, errlen, "alloc output failed");
        goto fail;
    }
    const char *name = "h264_videotoolbox";
#if defined(__ANDROID__)
    name = "libx264";
#endif
    const AVCodec *codec = avcodec_find_encoder_by_name(name);
    if (!codec) { snprintf(err, errlen, "encoder %s not found", name); goto fail; }
    e->vctx = avcodec_alloc_context3(codec);
    e->vctx->width = width;
    e->vctx->height = height;
    e->vctx->time_base = (AVRational){1, 90000};
    e->vctx->framerate = (AVRational){(int)(fps * 1000 + .5), 1000};
    e->vctx->pix_fmt = AV_PIX_FMT_YUV420P;
    e->vctx->gop_size = 250;
    e->vctx->max_b_frames = 0;
    if (e->ofmt->oformat->flags & AVFMT_GLOBALHEADER) e->vctx->flags |= AV_CODEC_FLAG_GLOBAL_HEADER;
#if defined(__ANDROID__)
    av_opt_set(e->vctx->priv_data, "preset", "medium", 0);
    av_opt_set(e->vctx->priv_data, "crf", "20", 0);
#else
    e->vctx->bit_rate = (int64_t)((double)width * height * fps * 0.10);
#endif
    if (avcodec_open2(e->vctx, codec, NULL) < 0) { snprintf(err, errlen, "avcodec_open2(video) failed"); goto fail; }
    e->vst = avformat_new_stream(e->ofmt, NULL);
    e->vst->time_base = e->vctx->time_base;
    if (avcodec_parameters_from_context(e->vst->codecpar, e->vctx) < 0) goto fail;
    e->sws = sws_getContext(width, height, AV_PIX_FMT_RGBA, width, height, AV_PIX_FMT_YUV420P, SWS_BILINEAR, NULL, NULL, NULL);
    if (!e->sws) goto fail;
    e->vframe = av_frame_alloc();
    e->vframe->format = AV_PIX_FMT_YUV420P;
    e->vframe->width = width;
    e->vframe->height = height;
    if (av_frame_get_buffer(e->vframe, 0) < 0) goto fail;
    e->pkt = av_packet_alloc();
    // 音轨必须在 avformat_write_header 之前加好：mp4 muxer 在写头部时才给每条流挂上
    // 私有数据（MOVTrack），头部之后再 new_stream 的话写它的 packet 会空指针崩溃。
    if (audio_rate > 0 && audio_channels > 0) {
        if (r_encoder_audio_init(e, audio_rate, audio_channels) < 0) {
            snprintf(err, errlen, "audio init failed");
            goto fail;
        }
    }
    if (avio_open(&e->ofmt->pb, path, AVIO_FLAG_WRITE) < 0) { snprintf(err, errlen, "avio_open failed"); goto fail; }
    AVDictionary *opts = NULL;
    av_dict_set(&opts, "movflags", "+faststart", 0);
    av_dict_set(&opts, "video_track_timescale", "90000", 0);
    if (avformat_write_header(e->ofmt, &opts) < 0) { snprintf(err, errlen, "write_header failed"); av_dict_free(&opts); goto fail; }
    av_dict_free(&opts);
    return e;
fail:
    return NULL;
}

// 加一帧画面（RGBA，width*height*4 字节）
static int r_encoder_add_video(REncoder *e, const unsigned char *rgba) {
    if (av_frame_make_writable(e->vframe) < 0) return -1;
    const uint8_t *src[1] = {rgba};
    int src_linesize[1] = {e->width * 4};
    sws_scale(e->sws, src, src_linesize, 0, e->height, e->vframe->data, e->vframe->linesize);
    e->vframe->pts = (int64_t)llround((double)e->vpts * 90000.0 / e->fps);
    e->vpts++;
    if (avcodec_send_frame(e->vctx, e->vframe) < 0) return -1;
    return r_enc_drain(e, e->vctx, e->vst);
}

// 开一条 AAC 音轨（s16 立体声交错，44100）
static int r_encoder_audio_init(REncoder *e, int rate, int channels) {
    const AVCodec *c = avcodec_find_encoder(AV_CODEC_ID_AAC);
    if (!c) return -1;
    e->actx = avcodec_alloc_context3(c);
    e->actx->sample_rate = rate;
    av_channel_layout_default(&e->actx->ch_layout, channels);
    e->actx->sample_fmt = AV_SAMPLE_FMT_FLTP;
    e->actx->time_base = (AVRational){1, rate};
    e->actx->bit_rate = 192000;
    if (e->ofmt->oformat->flags & AVFMT_GLOBALHEADER) e->actx->flags |= AV_CODEC_FLAG_GLOBAL_HEADER;
    if (avcodec_open2(e->actx, c, NULL) < 0) return -1;
    e->ast = avformat_new_stream(e->ofmt, NULL);
    e->ast->time_base = e->actx->time_base;
    avcodec_parameters_from_context(e->ast->codecpar, e->actx);
    e->a_frame_size = e->actx->frame_size;
    if (e->a_frame_size <= 0) e->a_frame_size = 1024;
    e->aframe = av_frame_alloc();
    e->aframe->format = AV_SAMPLE_FMT_FLTP;
    e->aframe->sample_rate = rate;
    e->aframe->nb_samples = e->a_frame_size;
    av_channel_layout_copy(&e->aframe->ch_layout, &e->actx->ch_layout);
    if (av_frame_get_buffer(e->aframe, 0) < 0) return -1;
    if (swr_alloc_set_opts2(&e->aswr, &e->actx->ch_layout, AV_SAMPLE_FMT_FLTP, rate, &e->actx->ch_layout, AV_SAMPLE_FMT_S16, rate, 0, NULL) < 0) return -1;
    if (swr_init(e->aswr) < 0) return -1;
    return 0;
}

// 送一块音频（frames 个采样帧，s16 立体声交错）；frames 必须等于一帧 AAC 的长度
static int r_encoder_add_audio(REncoder *e, const int16_t *in, int frames) {
    if (av_frame_make_writable(e->aframe) < 0) return -1;
    const uint8_t *inp[1] = {(const uint8_t *)in};
    int got = swr_convert(e->aswr, e->aframe->data, e->a_frame_size, inp, frames);
    if (got < 0) return -1;
    e->aframe->nb_samples = got;
    e->aframe->pts = e->apts;
    e->apts += got;
    if (avcodec_send_frame(e->actx, e->aframe) < 0) return -1;
    return r_enc_drain(e, e->actx, e->ast);
}

// 收尾：刷出编码器、写 trailer
static int r_encoder_finish(REncoder *e) {
    int ret = 0;
    avcodec_send_frame(e->vctx, NULL);
    if (r_enc_drain(e, e->vctx, e->vst) < 0) ret = -1;
    if (e->actx) {
        avcodec_send_frame(e->actx, NULL);
        if (r_enc_drain(e, e->actx, e->ast) < 0) ret = -1;
    }
    if (av_write_trailer(e->ofmt) < 0) ret = -1;
    return ret;
}

static void r_encoder_free(REncoder *e) {
    if (!e) return;
    if (e->ofmt && e->ofmt->pb) avio_closep(&e->ofmt->pb);
    if (e->sws) sws_freeContext(e->sws);
    if (e->vframe) av_frame_free(&e->vframe);
    if (e->aframe) av_frame_free(&e->aframe);
    if (e->pkt) av_packet_free(&e->pkt);
    if (e->aswr) swr_free(&e->aswr);
    if (e->vctx) avcodec_free_context(&e->vctx);
    if (e->actx) avcodec_free_context(&e->actx);
    if (e->ofmt) avformat_free_context(e->ofmt);
    free(e);
}

static int r_free(void *p) { free(p); return 0; }
*/
import "C"

import (
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"
	"unsafe"
)

// mobileMedia 让各入口函数知道现在是手机端（走 cgo 这套实现）
const mobileMedia = true

// mobileProbeVideo 对应桌面版 probeVideo（ffprobe JSON）：读宽高/帧率/帧数/旋转/HDR。
func mobileProbeVideo(path string) (videoMeta, error) {
	var info C.RProbe
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	if C.r_probe(cpath, &info) != 0 {
		return videoMeta{}, errors.New("读取视频信息失败")
	}
	var meta videoMeta
	meta.Width = int(info.width)
	meta.Height = int(info.height)
	meta.FPS = float64(info.fps)
	meta.Duration = float64(info.duration)
	if info.nb_frames > 0 {
		meta.FrameCount = int(info.nb_frames)
		meta.NbFrames = meta.FrameCount
	}
	if meta.FrameCount <= 0 && meta.Duration > 0 {
		meta.FrameCount = int(math.Round(meta.Duration * meta.FPS))
	}
	meta.Rotation = int(info.rotation)
	if meta.Rotation%180 == 90 {
		meta.Width, meta.Height = meta.Height, meta.Width
	}
	meta.HasAudio = info.has_audio != 0
	if info.hdr == 1 {
		meta.HDRTransfer = "smpte2084"
	} else if info.hdr == 2 {
		meta.HDRTransfer = "arib-std-b67"
	}
	if info.max_cll > 0 {
		meta.HDRPeak = float64(info.max_cll)
	} else if info.max_luminance > 0 {
		meta.HDRPeak = float64(info.max_luminance)
	}
	if meta.FrameCount <= 0 {
		return meta, errors.New("读不到视频帧数")
	}
	return meta, nil
}

// mobileProbePacketTimes 对应桌面版 probePacketTimes：packet pts（按显示顺序排序），
// flags 里带 D（AV_PKT_FLAG_DISCARD）的包跳过并计数。
func mobileProbePacketTimes(path string, nbFrames int) ([]float64, int, bool) {
	var times *C.double
	var discard *C.int
	var count C.int
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	if C.r_packet_times(cpath, &times, &discard, &count) != 0 || count <= 0 {
		return nil, 0, false
	}
	defer C.free(unsafe.Pointer(times))
	defer C.free(unsafe.Pointer(discard))
	n := int(count)
	all := unsafe.Slice((*float64)(unsafe.Pointer(times)), n)
	dis := unsafe.Slice((*int32)(unsafe.Pointer(discard)), n)
	out := make([]float64, 0, n)
	discarded := 0
	for i := 0; i < n; i++ {
		if dis[i] != 0 {
			discarded++
			continue
		}
		out = append(out, all[i])
	}
	sort.Float64s(out)
	if nbFrames > 0 && len(out)+discarded != nbFrames {
		return nil, discarded, false
	}
	return out, discarded, true
}

// mobileReadOnlyTimes 对应桌面版 readOnlyTimes：先 packet，数量对不上再逐帧解码兜底
func mobileReadOnlyTimes(path string, nbFrames int) []float64 {
	if times, _, ok := mobileProbePacketTimes(path, nbFrames); ok {
		return times
	}
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var times *C.double
	var count C.int
	if C.r_frame_times(cpath, &times, &count) != 0 || count <= 0 {
		return nil
	}
	defer C.free(unsafe.Pointer(times))
	out := append([]float64(nil), unsafe.Slice((*float64)(unsafe.Pointer(times)), int(count))...)
	sort.Float64s(out)
	return out
}

// rotateRGBA 把 RGBA 图顺时针旋转 deg 度（90/180/270）。
// 桌面版靠 ffmpeg 的 autorotate + transpose 滤镜，手机版解码后自己转。
func rotateRGBA(src *image.RGBA, deg int) *image.RGBA {
	deg = ((deg % 360) + 360) % 360
	if deg == 0 {
		return src
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	var dst *image.RGBA
	if deg == 180 {
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				so := src.PixOffset(w-1-x, h-1-y)
				do := dst.PixOffset(x, y)
				copy(dst.Pix[do:do+4], src.Pix[so:so+4])
			}
		}
		return dst
	}
	dst = image.NewRGBA(image.Rect(0, 0, h, w))
	// 90° 顺时针：原 (x,y) 落到 (h-1-y, x)；270°：原 (x,y) 落到 (y, w-1-x)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			so := src.PixOffset(x, y)
			var do int
			if deg == 90 {
				do = dst.PixOffset(h-1-y, x)
			} else {
				do = dst.PixOffset(y, w-1-x)
			}
			copy(dst.Pix[do:do+4], src.Pix[so:so+4])
		}
	}
	return dst
}

// mobileFrameReader 对应桌面版的 frameReader（ffmpeg 子进程 + 管道）
type mobileFrameReader struct {
	reader        *C.RReader
	width, height int // 旋转之后（最终）的尺寸
	preW, preH    int // 解码出来（旋转之前）的尺寸
	rotate        int
	buf           []byte
	cur           *image.RGBA
	index         int
}

// mobileNewFrameReader 开一个顺序解码器；filter 是 HDR 还原等解码滤镜（旋转在 Go 里做，不放进滤镜），
// rotate 是要顺时针转的角度（autorotate + 手动旋转合起来）
func mobileNewFrameReader(path string, width, height int, filter string, seekTime float64, rotate int) (*frameReader, error) {
	preW, preH := width, height
	if rotate%180 == 90 {
		preW, preH = height, width
	}
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	cfilter := C.CString(filter)
	defer C.free(unsafe.Pointer(cfilter))
	r := C.r_reader_open(cpath, C.int(preW), C.int(preH), cfilter)
	if r == nil {
		return nil, fmt.Errorf("打不开视频: %s", path)
	}
	mr := &mobileFrameReader{reader: r, width: width, height: height, preW: preW, preH: preH, rotate: rotate, index: -1, buf: make([]byte, preW*preH*4), cur: image.NewRGBA(image.Rect(0, 0, width, height))}
	if seekTime > 0 {
		if C.r_reader_seek(r, C.double(seekTime)) != 0 {
			C.r_reader_close(r)
			return nil, errors.New("seek 失败")
		}
	}
	return &frameReader{mob: mr}, nil
}

func (r *mobileFrameReader) advance() bool {
	if C.r_reader_next(r.reader, (*C.uchar)(unsafe.Pointer(&r.buf[0]))) != 1 {
		return false
	}
	r.index++
	pre := &image.RGBA{Pix: r.buf, Stride: r.preW * 4, Rect: image.Rect(0, 0, r.preW, r.preH)}
	rot := rotateRGBA(pre, r.rotate)
	if rot == pre {
		r.cur = pre
	} else {
		r.cur = rot
	}
	return true
}

func (r *mobileFrameReader) frame(index int) *image.RGBA {
	for r.index < index {
		if !r.advance() {
			return nil
		}
	}
	return r.cur
}

func (r *mobileFrameReader) close() {
	if r.reader != nil {
		C.r_reader_close(r.reader)
		r.reader = nil
	}
}

// mobileDecodeRawFrameAt 对应桌面版 decodeRawFrameAt：取某时刻的一帧原始画面（对齐向导用）。
// 和桌面一样会按显示矩阵自动转正（不做手动旋转 / HDR 还原）。
func mobileDecodeRawFrameAt(path string, t float64) (*image.RGBA, error) {
	meta, err := mobileProbeVideo(path)
	if err != nil {
		return nil, err
	}
	// probe 出来的 Width/Height 已经是转正后的尺寸；解码前的尺寸要换回来
	preW, preH := meta.Width, meta.Height
	if meta.Rotation%180 == 90 {
		preW, preH = preH, preW
	}
	// meta.Rotation 是 ffprobe 的显示矩阵角度，和 ffmpeg 自动旋转的方向相反
	mr, err := mobileNewFrameReader(path, meta.Width, meta.Height, "", t, (360-meta.Rotation)%360)
	if err != nil {
		return nil, err
	}
	defer mr.mob.close()
	img := mr.mob.frame(0)
	if img == nil {
		return nil, errors.New("解码帧失败")
	}
	_ = preW
	_ = preH
	out := image.NewRGBA(image.Rect(0, 0, img.Bounds().Dx(), img.Bounds().Dy()))
	copy(out.Pix, img.Pix)
	return out, nil
}

// mobileGetImageByFrame 对应桌面版 GetImageByFrame（-ss 取一帧 png）。
func mobileGetImageByFrame(m *RotaenoVideoManager, frame int) (*image.RGBA, error) {
	m.mutex.Lock()
	if frame < 1 || frame > len(m.times) {
		m.mutex.Unlock()
		return nil, fmt.Errorf("帧号 %d 超出范围", frame)
	}
	t := m.times[frame-1]
	meta := m.meta
	cfg := m.config.VideoConfig
	rot := cfg.Rotate
	path := m.filePath
	m.mutex.Unlock()
	w, h := meta.Width, meta.Height
	if rot == 90 || rot == 270 {
		w, h = h, w
	}
	total := ((360-meta.Rotation)%360 + rot) % 360
	mr, err := mobileNewFrameReader(path, w, h, buildHDRFilter(cfg, meta), t, total)
	if err != nil {
		return nil, err
	}
	defer mr.mob.close()
	img := mr.mob.frame(0)
	if img == nil {
		return nil, errors.New("解码帧失败")
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	copy(out.Pix, img.Pix)
	return out, nil
}

// mobileDecodeAudioSamples 对应桌面版 decodeAudioSamples：解成单声道 s16le 44.1kHz。
func mobileDecodeAudioSamples(m *RotaenoVideoManager) []int16 {
	m.mutex.Lock()
	path := m.filePath
	m.mutex.Unlock()
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var out *C.int16_t
	n := C.r_decode_audio(cpath, &out, 1)
	if n <= 0 || out == nil {
		return nil
	}
	defer C.free(unsafe.Pointer(out))
	samples := unsafe.Slice((*int16)(unsafe.Pointer(out)), int(n))
	res := make([]int16, int(n))
	copy(res, samples)
	m.log.Info("mobile: decoded %d audio samples (%.3fs)", len(res), float64(len(res))/44100)
	return res
}

// mobileReadDegrees 对应桌面版 readDegrees：解码每一帧、取四个角的 10x10 色块拼成 20x20 RGB 图。
func (m *RotaenoVideoManager) mobileReadDegrees() {
	m.log.Debug("enter mobileReadDegrees")
	defer m.log.Debug("exit mobileReadDegrees")
	defer func() {
		m.mutex.Lock()
		m.readingDegree = false
		m.degreesDone = true
		m.updateReadFrameLocked()
		m.mutex.Unlock()
	}()
	m.mutex.Lock()
	meta := m.meta
	cfg := m.config.VideoConfig
	rot := cfg.Rotate
	path := m.filePath
	m.mutex.Unlock()
	w, h := meta.Width, meta.Height
	if rot == 90 || rot == 270 {
		w, h = h, w
	}
	total := ((360-meta.Rotation)%360 + rot) % 360
	mr, err := mobileNewFrameReader(path, w, h, buildHDRFilter(cfg, meta), 0, total)
	if err != nil {
		m.log.Error("mobile readDegrees: %s", err.Error())
		m.setFailStatus("读取视频画面失败")
		return
	}
	defer mr.mob.close()
	const cornerSize = 10
	const outputSize = cornerSize * 2
	buf := make([]byte, outputSize*outputSize*3)
	for {
		if m.stopRequested() {
			return
		}
		img := mr.mob.frame(mr.mob.index + 1)
		if img == nil {
			break
		}
		// 四角 10x10 拼成 20x20：上排 左上|右上，下排 左下|右下
		fill := func(dstX, dstY, srcX, srcY int) {
			for y := 0; y < cornerSize; y++ {
				so := img.PixOffset(srcX, srcY+y)
				do := ((dstY+y)*outputSize + dstX) * 3
				for x := 0; x < cornerSize; x++ {
					buf[do+x*3] = img.Pix[so+x*4]
					buf[do+x*3+1] = img.Pix[so+x*4+1]
					buf[do+x*3+2] = img.Pix[so+x*4+2]
				}
			}
		}
		fill(0, 0, 0, 0)
		fill(cornerSize, 0, w-cornerSize, 0)
		fill(0, cornerSize, 0, h-cornerSize)
		fill(cornerSize, cornerSize, w-cornerSize, h-cornerSize)
		degree := getDegreeFromBuffer(buf, outputSize, outputSize, 3)
		m.mutex.Lock()
		m.addDegreeLocked(degree)
		m.updateReadFrameLocked()
		count := len(m.degrees)
		limit := m.meta.FrameCount + 100
		m.mutex.Unlock()
		if count > limit {
			m.log.Error("read too many corner frames (%d > %d), abort", count, limit)
			break
		}
	}
	m.mutex.Lock()
	count := len(m.degrees)
	m.mutex.Unlock()
	m.log.Info("read %d frame degrees", count)
}

// mobileReadFrameTimestamps 对应桌面版的逐帧时间戳兜底。
func (m *RotaenoVideoManager) mobileReadFrameTimestamps() {
	start := time.Now()
	m.mutex.Lock()
	path := m.filePath
	m.mutex.Unlock()
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var times *C.double
	var count C.int
	if C.r_frame_times(cpath, &times, &count) != 0 || count <= 0 {
		m.setFailStatus("读取时间戳失败")
		return
	}
	defer C.free(unsafe.Pointer(times))
	for _, t := range unsafe.Slice((*float64)(unsafe.Pointer(times)), int(count)) {
		if m.stopRequested() {
			return
		}
		m.mutex.Lock()
		m.times = append(m.times, float64(t))
		m.updateReadFrameLocked()
		m.mutex.Unlock()
	}
	m.mutex.Lock()
	if len(m.times) > 0 {
		m.meta.FrameCount = len(m.times)
	}
	m.mutex.Unlock()
	m.log.Info("frame scan finished in %v", time.Since(start))
}

// ---------------- 手机端编码器 ----------------

type mobileVideoEncoder struct {
	enc        *C.REncoder
	width      int
	height     int
	fps        float64
	outputPath string
	tempPath   string
	frames     int
	closed     bool
	audio      []int16 // 立体声交错 PCM
	audioPos   int     // 已经送给编码器的采样帧数
	hasAudio   bool
}

func newMobileVideoEncoder(width, height int, fps float64, audioPath, outputPath string, frameEdges []float64) (*videoEncoder, error) {
	temp := outputPath + ".tmp.mp4"
	var audio []int16
	if audioPath != "" {
		if samples, err := readWAVSamples(audioPath); err == nil && len(samples) > 0 {
			audio = samples
		}
	}
	audioRate, audioChannels := C.int(0), C.int(0)
	if len(audio) > 0 {
		audioRate, audioChannels = 44100, 2
	}
	cpath := C.CString(temp)
	defer C.free(unsafe.Pointer(cpath))
	var errbuf [256]C.char
	// 有没有音轨要在建编码器时就知道：音轨必须在 avformat_write_header 之前加好
	enc := C.r_encoder_open(cpath, C.int(width), C.int(height), C.double(fps), audioRate, audioChannels, &errbuf[0], 256)
	if enc == nil {
		return nil, fmt.Errorf("启动编码器失败: %s", C.GoString(&errbuf[0]))
	}
	m := &mobileVideoEncoder{enc: enc, width: width, height: height, fps: fps, outputPath: outputPath, tempPath: temp, closed: false, audio: audio, hasAudio: len(audio) > 0}
	return &videoEncoder{mob: m}, nil
}

func (m *mobileVideoEncoder) writeFrame(img *image.RGBA) error {
	if m.closed {
		return errors.New("编码器已经关闭")
	}
	if len(img.Pix) != m.width*m.height*4 {
		return fmt.Errorf("画面尺寸不匹配")
	}
	if C.r_encoder_add_video(m.enc, (*C.uchar)(unsafe.Pointer(&img.Pix[0]))) != 0 {
		return errors.New("写入画面失败")
	}
	m.frames++
	// 按时间把对应的音频样本送进编码器（交错着写，muxer 才不会乱）
	if m.hasAudio {
		total := len(m.audio) / 2
		target := int(float64(m.frames) / m.fps * 44100)
		for m.audioPos+1024 <= target && m.audioPos+1024 <= total {
			if C.r_encoder_add_audio(m.enc, (*C.int16_t)(unsafe.Pointer(&m.audio[m.audioPos*2])), 1024) != 0 {
				return errors.New("写入音频失败")
			}
			m.audioPos += 1024
		}
	}
	return nil
}

func (m *mobileVideoEncoder) close(success bool) error {
	if m.closed {
		return nil
	}
	m.closed = true
	if !success {
		C.r_encoder_free(m.enc)
		m.enc = nil
		os.Remove(m.tempPath)
		return errors.New("输出被中断")
	}
	if m.hasAudio {
		total := len(m.audio) / 2
		for m.audioPos < total {
			block := make([]int16, 1024*2)
			n := total - m.audioPos
			if n > 1024 {
				n = 1024
			}
			copy(block, m.audio[m.audioPos*2:m.audioPos*2+n*2])
			if C.r_encoder_add_audio(m.enc, (*C.int16_t)(unsafe.Pointer(&block[0])), 1024) != 0 {
				break
			}
			m.audioPos += 1024
		}
	}
	if C.r_encoder_finish(m.enc) != 0 {
		C.r_encoder_free(m.enc)
		m.enc = nil
		os.Remove(m.tempPath)
		return errors.New("ffmpeg 编码失败")
	}
	C.r_encoder_free(m.enc)
	m.enc = nil
	os.Remove(m.outputPath)
	if err := os.Rename(m.tempPath, m.outputPath); err != nil {
		return fmt.Errorf("重命名输出文件失败: %w", err)
	}
	return nil
}

// ---------------- 手机端音频：按采样对齐 / 缩放 / 混合，写 WAV ----------------

func mobileDecodeStereo(path string) []int16 {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var out *C.int16_t
	n := C.r_decode_audio(cpath, &out, 2)
	if n <= 0 || out == nil {
		return nil
	}
	defer C.free(unsafe.Pointer(out))
	res := make([]int16, int(n)*2)
	copy(res, unsafe.Slice((*int16)(unsafe.Pointer(out)), int(n)*2))
	return res
}

func writeWAVStereo(path string, samples []int16) error {
	n := len(samples) * 2
	buf := make([]byte, 44+n)
	copy(buf[0:4], "RIFF")
	put := func(off int, v uint32) {
		buf[off] = byte(v)
		buf[off+1] = byte(v >> 8)
		buf[off+2] = byte(v >> 16)
		buf[off+3] = byte(v >> 24)
	}
	put(4, uint32(36+n))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	put(16, 16)
	buf[20] = 1
	buf[21] = 0
	buf[22] = 2
	buf[23] = 0
	put(24, 44100)
	put(28, 44100*4)
	buf[32] = 4
	buf[33] = 0
	buf[34] = 16
	copy(buf[36:40], "data")
	put(40, uint32(n))
	for i, v := range samples {
		buf[44+i*2] = byte(v)
		buf[44+i*2+1] = byte(uint16(v) >> 8)
	}
	return os.WriteFile(path, buf, 0644)
}

func readWAVSamples(path string) ([]int16, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) < 44 || string(data[0:4]) != "RIFF" {
		return nil, errors.New("不是 wav")
	}
	// 找 data chunk（我们这个 wav 是固定 44 字节头）
	pcm := data[44:]
	n := len(pcm) / 2
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(uint16(pcm[i*2]) | uint16(pcm[i*2+1])<<8)
	}
	return out, nil
}

// mobileBuildOutputAudio 对应桌面版 buildOutputAudio（atrim/adelay/volume/amix）：
// 把主视频 / 背景视频的音轨按各自起点、时长、音量混成一段 44100 立体声 s16，写成 WAV。
func (m *RotaenoVideoManager) mobileBuildOutputAudio(tempDir string, mainVolume, bgVolume, offset float64, fromBg bool, duration, fromTime float64, bgPath string, bgHasAudio bool) (string, error) {
	type track struct {
		path   string
		volume float64
		start  float64
	}
	var tracks []track
	m.mutex.Lock()
	hasMainAudio := m.meta.HasAudio
	mainPath := m.filePath
	m.mutex.Unlock()
	if hasMainAudio {
		start := 0.0
		if fromBg {
			start = -offset
		}
		tracks = append(tracks, track{mainPath, mainVolume, start - fromTime})
	}
	if bgHasAudio {
		start := offset
		if fromBg {
			start = 0
		}
		tracks = append(tracks, track{bgPath, bgVolume, start - fromTime})
	}
	total := int(math.Round(duration * 44100))
	if total <= 0 {
		return "", nil
	}
	acc := make([]int32, total*2)
	for _, t := range tracks {
		samples := mobileDecodeStereo(t.path)
		if len(samples) == 0 {
			continue
		}
		outOff := int(math.Round(math.Max(0, t.start) * 44100))
		srcOff := int(math.Round(math.Max(0, -t.start) * 44100))
		if outOff >= total {
			continue
		}
		n := total - outOff
		if avail := len(samples)/2 - srcOff; avail < n {
			n = avail
		}
		for i := 0; i < n; i++ {
			for c := 0; c < 2; c++ {
				acc[(outOff+i)*2+c] += int32(float64(samples[(srcOff+i)*2+c]) * t.volume)
			}
		}
	}
	out := make([]int16, total*2)
	for i, v := range acc {
		if v > 32767 {
			v = 32767
		}
		if v < -32768 {
			v = -32768
		}
		out[i] = int16(v)
	}
	p := filepath.Join(tempDir, "audio.wav")
	if err := writeWAVStereo(p, out); err != nil {
		return "", err
	}
	return p, nil
}

// mobileExtractAudio 对应桌面版 extractAudio：解出整段音轨（立体声 44.1k s16 WAV）
func mobileExtractAudio(input, tempDir string) (string, error) {
	samples := mobileDecodeStereo(input)
	if len(samples) == 0 {
		return "", errors.New("没有音频")
	}
	p := filepath.Join(tempDir, "audio.wav")
	if err := writeWAVStereo(p, samples); err != nil {
		return "", err
	}
	return p, nil
}
