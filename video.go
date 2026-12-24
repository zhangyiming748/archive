package archive

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhangyiming748/FastMediaInfo"
	"github.com/zhangyiming748/stand"
)

// opusStereoDownmix libopus 只支持有限的声道布局(如 5.1(side) 等非标布局会报 Invalid channel layout),
// 通过 pan 滤镜显式降级为立体声,表达式中不存在的声道自动按 0 处理,不影响原有的立体声/单声道输入
const opusStereoDownmix = "pan=stereo|c0=FL+0.5*FC+0.5*BL+0.5*SL|c1=FR+0.5*FC+0.5*BR+0.5*SR"

// 转换mkv文件为h265格式,但保留全部的音频轨,字幕轨
// ffmpeg -i .\天将雄狮.Dragon.Blade.2015.BluRay.1080p.x265.10bit.MNHD-FRDS.mkv -map 0 -c:v libx265 -c:a aac -tag:v hvc1 -c:s copy 天将雄狮.mkv
// interpolate60FPS 为 true 时,仅对低于60fps的视频做运动补偿插值;false 保持原帧率.
func ConvertMKV2H265(src string, fhd, interpolate60FPS bool) {
	log.Printf("处理视频文件:%s\n", src)
	reencodeH265(src, fhd, false, 0, ".mkv", h265ArgsOptions{Container: ".mkv", Preset: "medium", CRF: "28", Interpolate60FPS: interpolate60FPS})
}

/*
最终转换视频文件为带hvc1标签的MP4文件;含任意字幕轨的MKV例外,保持MKV容器并复制全部字幕.
limit 控制 FFmpeg 可使用的 CPU 线程数,填几就是几;填 0 时同样传 0,由 FFmpeg 自行使用全部线程
interpolate60FPS 控制是否对低于60fps的视频做运动补偿插值;false 保持原帧率
*/
func Convert2H265(src string, fhd, force bool, limit int, interpolate60FPS bool) {
	isMKV := strings.EqualFold(filepath.Ext(src), ".mkv")
	hasSubtitles := isMKV && hasSubtitleStream(src)
	if shouldKeepMKVContainer(isMKV, hasSubtitles) {
		log.Printf("检测到含字幕轨的mkv文件:%s,保持mkv容器并复制全部字幕", src)
		reencode2H265KeepContainer(src, fhd, force, limit, interpolate60FPS)
		return
	}
	reencodeH265(src, fhd, force, limit, ".mp4", h265ArgsOptions{Container: ".mp4", Preset: "slow", Interpolate60FPS: interpolate60FPS})
}

// shouldKeepMKVContainer 只有含字幕轨的MKV才保留原容器;无字幕MKV也走普通MP4流程.
func shouldKeepMKVContainer(isMKV, hasSubtitles bool) bool {
	return isMKV && hasSubtitles
}

/*
最终转换视频文件为带hvc1标签的MP4文件
interpolate60FPS 为 true 时,仅对低于60fps的视频做运动补偿插值;false 保持原帧率
*/
func Convert2H265MP4(src string, fhd, force, interpolate60FPS bool) (success bool) {
	return reencodeH265(src, fhd, force, 0, ".mp4", h265ArgsOptions{Container: ".mp4", Preset: "slow", Interpolate60FPS: interpolate60FPS})
}

// isEncodedByLibx265 通过 ffprobe 读取视频流的 encoder 标签判断是否由 libx265 编码.
// libx265 编码的文件流标签形如 "Lavc... libx265";
// 硬件编码器不会带该标签,例如 NVENC HEVC,QSV,AMF 或 VideoToolbox 编码的文件.
// ffprobe 不可用或标签缺失时返回 false(保守处理,继续走重编码流程).
func isEncodedByLibx265(src string) bool {
	cmd := exec.Command("ffprobe", "-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream_tags=encoder",
		"-of", "default=noprint_wrappers=1", src)
	output, err := cmd.CombinedOutput()
	if err != nil {
		log.Printf("ffprobe检测编码器失败,按非libx265处理:%v\n", err)
		return false
	}
	// 标签格式如 "encoder=Lavc62.28.102 libx265"(MKV中为大写ENCODER=)
	return strings.Contains(string(output), "libx265")
}

// hasSubtitleStream 通过 ffprobe 检测文件是否包含字幕流.
// 用于决定是否需要在 ffmpeg 命令中显式映射并以 copy 方式保留全部字幕轨;
// ffprobe 不可用或检测失败时返回 false(按无字幕处理,保持原有转换行为).
func hasSubtitleStream(src string) bool {
	cmd := exec.Command("ffprobe", "-v", "error",
		"-select_streams", "s",
		"-show_entries", "stream=index",
		"-of", "csv=p=0", src)
	output, err := cmd.Output()
	if err != nil {
		log.Printf("ffprobe检测字幕流失败,按无字幕处理:%v\n", err)
		return false
	}
	return len(strings.TrimSpace(string(output))) > 0
}

// appendSubtitleCopyArgs 检测到字幕流时,显式映射全部视频/音频/字幕流并以 copy 原样保留字幕轨.
// 一旦使用了 -map,ffmpeg 的默认流选择会被完全禁用,因此视频流和音频流也需要一并显式映射;
// 映射说明符后的 ? 表示该类型流不存在时不报错.
func appendSubtitleCopyArgs(args []string, src string) []string {
	if !hasSubtitleStream(src) {
		return args
	}
	log.Printf("检测到字幕流,全部字幕轨原样(copy)保留,不做转码:%s\n", src)
	args = append(args, "-map", "0:v?", "-map", "0:a?", "-map", "0:s?")
	args = append(args, "-c:s", "copy")
	return args
}

// scaleTo1080pFilter 把超过 1080p 的画面按短边 1080 等比缩小,长宽都取偶数以适配 yuv420
const scaleTo1080pFilter = "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2"

const targetVideoFPS = 60.0

// minterpolate60FPSFilter 使用运动补偿插值生成中间帧,而不是简单复制帧.
const minterpolate60FPSFilter = "minterpolate=fps=60:mi_mode=mci"

// h265ArgsOptions 描述各转码入口在参数上的差异,参数的实际拼装全部集中在 buildH265StreamArgs
type h265ArgsOptions struct {
	Container        string // 输出容器扩展名(小写,如 ".mp4"、".mkv"),用于判断容器是否与源一致
	Limit            int    // FFmpeg 线程数上限,0 表示由 FFmpeg 自行决定
	FHD              bool   // 源超过 1080p 时是否缩放到 1080p
	Preset           string // x265 preset
	CRF              string // 非空时直接使用该值,为空则按源视频参数动态推导
	Interpolate60FPS bool   // 为 true 且源低于60fps时运动插值到60fps;false 保持原帧率
}

// h265StreamPlan 是一次 H.265 转换在视频/音频参数层面的结果
type h265StreamPlan struct {
	Args      []string // 需要追加到 -i 之后的参数
	Skipped   bool     // 源文件已是目标状态,调用方应直接返回
	Reencoded bool     // true 表示真正重编码,false 表示仅重新封装(流拷贝)
}

// buildH265StreamArgs 统一拼装 H.265 转换的视频/音频参数.
// 所有转码入口都只调用它,调整编码参数(CRF、像素格式、x265 参数、preset、音频等)只需要改这一处.
func buildH265StreamArgs(src string, mi *FastMediaInfo.PrettyInfo, opts h265ArgsOptions) h265StreamPlan {
	vInfo := mi.Video
	needsResize := opts.FHD && overFHD(vInfo)
	needsInterpolation := needs60FPSInterpolation(vInfo, opts.Interpolate60FPS)

	// 只有 HEVC、确实由 libx265 产出、且容器与输出一致时,才可能只需重新封装;
	// 即使是 HEVC,只要来自硬件编码器(NVENC/QSV/AMF/VideoToolbox 等)或非 libx265 产出,也要重编码.
	// 需要补帧时不能跳过或流拷贝,否则不会经过 minterpolate.
	alreadyLibx265 := isH265(vInfo) && isEncodedByLibx265(src) && strings.EqualFold(filepath.Ext(src), opts.Container)
	if alreadyLibx265 && hasTag(vInfo) && !needsResize && !needsInterpolation {
		log.Printf("跳过已经是h265编码并且带有hvc1标签且分辨率/帧率符合要求的视频文件:%s\n", src)
		return h265StreamPlan{Skipped: true}
	}

	// 只是补 hvc1 标签且不用缩放/补帧时才能走流拷贝:-vf 与 -c:v copy 互斥,同时使用会被 FFmpeg 直接拒绝
	if alreadyLibx265 && !needsResize && !needsInterpolation {
		log.Printf("处理HEVC编码但是不带有hvc1标签的视频文件:%s\n", src)
		return h265StreamPlan{Args: []string{"-c:v", "copy", "-c:a", "copy", "-tag:v", "hvc1"}}
	}

	if alreadyLibx265 {
		log.Printf("处理HEVC编码带有hvc1标签但分辨率或帧率不符合要求的视频文件:%s\n", src)
	} else if isH265(vInfo) {
		log.Printf("视频是HEVC编码但非libx265编码器产出,使用libx265重新编码:%s\n", src)
	} else {
		log.Printf("处理不是HEVC编码的视频文件:%s\n", src)
	}

	// 像素格式/CRF/x265 参数由源视频分辨率、帧率、位深、源码率动态推导
	profile := deriveX265EncodeProfile(mi, opts.FHD, opts.Limit)
	crf := profile.CRF
	if opts.CRF != "" {
		crf = opts.CRF
	}

	var args []string
	args = append(args, "-c:v", "libx265")
	args = append(args, "-tag:v", "hvc1")
	args = append(args, "-c:a", "libopus")
	args = append(args, "-b:a", "160k")
	args = append(args, "-application", "audio")
	args = append(args, "-af", opusStereoDownmix)
	args = append(args, "-preset", opts.Preset)
	args = append(args, "-crf", crf)
	args = append(args, "-pix_fmt", profile.PixFmt)
	// x265 自己的线程池不受 ffmpeg -threads 约束,必须用 pools 显式限制(已由推导函数拼好)
	args = append(args, "-x265-params", profile.X265Params)
	var filters []string
	if needsResize {
		filters = append(filters, scaleTo1080pFilter)
	}
	if needsInterpolation {
		filters = append(filters, minterpolate60FPSFilter)
		log.Printf("已开启60fps补帧:源帧率%.3ffps,使用运动补偿插值:%s\n", sourceVideoFPS(vInfo), src)
	}
	if len(filters) > 0 {
		args = append(args, "-vf", strings.Join(filters, ","))
	}
	return h265StreamPlan{Args: args, Reencoded: true}
}

// needs60FPSInterpolation 仅在调用方显式开启且能确认源帧率低于60fps时补帧.
// 帧率未知时不猜测,避免对无法探测帧率的输入额外执行昂贵的运动估计.
func needs60FPSInterpolation(vInfo FastMediaInfo.Video, enabled bool) bool {
	fps := sourceVideoFPS(vInfo)
	return enabled && fps > 0 && fps < targetVideoFPS
}

// sourceVideoFPS 优先使用帧率分子/分母,避免29.97等帧率被四舍五入后影响60fps边界判断.
func sourceVideoFPS(vInfo FastMediaInfo.Video) float64 {
	num := atofOrZero(vInfo.FrameRateNum)
	den := atofOrZero(vInfo.FrameRateDen)
	if num > 0 && den > 0 {
		return num / den
	}
	return atofOrZero(vInfo.FrameRate)
}

// appendStreamMapping 按容器决定音轨/字幕轨的保留方式:
// MKV 支持任意字幕格式,直接用 -map 0 保留全部轨道并 copy 字幕;
// 其他容器默认只选一条流,检测到字幕流时才显式映射全部流并 copy 字幕轨
func appendStreamMapping(args []string, src, container string) []string {
	if container == ".mkv" {
		return append(args, "-map", "0", "-c:s", "copy")
	}
	return appendSubtitleCopyArgs(args, src)
}

// reencodeH265 是所有 H.265 转码入口共用的执行骨架:探测 → 拼参数 → 执行 → 收尾.
// 各入口只需描述差异(finalExt 决定最终扩展名,opts 决定编码参数).
// finalExt 为空字符串表示保持源文件的扩展名.
func reencodeH265(src string, fhd, force bool, limit int, finalExt string, opts h265ArgsOptions) bool {
	mi := FastMediaInfo.GetStandMediaInfo(src)
	vInfo := mi.Video

	var args []string
	// 输入侧 -threads 限制解码线程,filter_threads 限制滤镜线程(x265 编码器线程通过 pools 控制)
	if limit > 0 {
		args = append(args, "-threads", strconv.Itoa(limit))
		args = append(args, "-filter_threads", strconv.Itoa(limit))
	}
	args = append(args, "-i", src)

	opts.FHD = fhd
	opts.Limit = limit
	plan := buildH265StreamArgs(src, mi, opts)
	if plan.Skipped {
		return false
	}
	args = append(args, plan.Args...)
	args = appendStreamMapping(args, src, opts.Container)
	// 输出侧 -threads 限制编码器线程
	if limit > 0 {
		args = append(args, "-threads", strconv.Itoa(limit))
	}
	args = append(args, "-map_chapters", "-1")
	dst := replaceExt(src, "_tmp"+opts.Container)
	if force {
		args = append(args, "-y")
		log.Printf("强制覆盖输出文件:%s\n", dst)
	}
	args = append(args, dst)

	// 打印视频信息用于调试
	log.Printf("视频信息 - 格式:%s, 编码:%s, 分辨率:%sx%s, 帧率:%s, 帧数:%s\n",
		vInfo.Format, vInfo.CodecID, vInfo.Width, vInfo.Height, vInfo.FrameRate, vInfo.FrameCount)

	cmd := exec.Command("ffmpeg", args...)
	log.Printf("开始执行命令:%s\n", cmd.String())
	if err := stand.ExecCommandWithBar(cmd, src); err != nil {
		log.Printf("转换失败:%v\n", err)
		return false
	}

	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(dst)
	return finalizeReencode(src, dst, finalExt, plan.Reencoded)
}

// finalizeReencode 在转码成功后替换源文件:比较体积、删除源文件、把临时文件改名到最终文件名.
// 所有转码入口共用这一套收尾逻辑.
func finalizeReencode(src, dst, finalExt string, reencoded bool) bool {
	diffSize(src, dst)
	// 如果是 WMV 文件,不删除源文件,直接返回
	if strings.ToLower(filepath.Ext(src)) == ".wmv" {
		log.Printf("WMV 文件已转换,保留原始文件: %s\n", src)
		return false
	}
	// 转换的首要目的是统一到 H.265,体积变大不阻塞替换,只告警
	if reencoded && !smallerThanSource(src, dst) {
		log.Printf("警告:重编码后体积未减少,仍替换为 H.265:%s\n", src)
	}
	// 先尝试删除源文件
	if err := os.Remove(src); err != nil {
		log.Printf("删除源文件失败:%v\t尝试重命名源文件,添加 should_be_deleted\n", err)
		//尝试重命名源文件,添加 should_be_deleted
		if err := os.Rename(src, replaceExt(src, ".should_be_deleted")); err != nil {
			log.Fatalf("重命名文件失败:%v\n", err)
		}
	}
	// 源文件删除成功后,等待短暂时间确保文件句柄完全释放
	time.Sleep(100 * time.Millisecond)
	target := src
	if finalExt != "" {
		target = replaceExt(src, finalExt)
	}
	if err := os.Rename(dst, target); err != nil {
		log.Fatalf("重命名文件失败:%v\n", err)
	}
	return true
}

// x265EncodeProfile 是由源视频探测结果推导出的一组编码参数
type x265EncodeProfile struct {
	PixFmt     string // 输出像素格式,由源位深与色彩传输特性决定
	CRF        string // 恒定质量因子,由分辨率/帧率/源码率综合推导
	X265Params string // libx265 的码率分配与心理视觉参数
}

// deriveX265EncodeProfile 在调用 ffmpeg 之前,先用 mediainfo 探测到的源参数推导 H.265 编码参数,
// 避免对所有视频套用同一组写死的值:参数过松会让纯色/渐变区域连成模糊的块(色带),
// 参数过紧则白白牺牲体积和编码时间.
func deriveX265EncodeProfile(mi *FastMediaInfo.PrettyInfo, fhd bool, limit int) x265EncodeProfile {
	vInfo := mi.Video
	gInfo := mi.General

	srcW := atoiOrZero(vInfo.Width)
	srcH := atoiOrZero(vInfo.Height)

	// 输出分辨率:fhd 且源超过 1080p 时会被缩放,CRF 要按缩放后的分辨率取档
	outW, outH := srcW, srcH
	if fhd && overFHD(vInfo) {
		if srcW >= srcH && srcH > 0 {
			outH = 1080
			outW = srcW * 1080 / srcH
		} else if srcW > 0 {
			outW = 1920
			outH = srcH * 1920 / srcW
		}
	}
	shortSide := outW
	if outH < shortSide {
		shortSide = outH
	}
	if shortSide == 0 {
		shortSide = 1080 // 探测失败时按 1080p 保守处理
	}
	fps := atofOrZero(vInfo.FrameRate)
	if fps <= 0 {
		fps = 25
	}
	bitDepth := atoiOrZero(vInfo.BitDepth)
	hdr := isHDRTransfer(vInfo.TransferCharacteristics)

	// 10bit 源与 HDR 源必须保持 10bit:降到 8bit 后暗部渐变和纯色区域的量化误差会连成片,
	// 观感上就是"模糊的块"和"奇怪的阴影";x265 的 10bit 开销很小,换来的是明显的色带抑制
	pixFmt := "yuv420p"
	if bitDepth >= 10 || hdr {
		pixFmt = "yuv420p10le"
	}

	crf := h265BaseCRF(shortSide)
	reasons := []string{fmt.Sprintf("输出分辨率%dx%d基准CRF%d", outW, outH, crf)}

	// 10bit 在同视觉质量下允许略高的 CRF;HDR 画面对精度要求更高,反向收紧
	if bitDepth >= 10 {
		crf++
		reasons = append(reasons, "10bit源+1")
	}
	if hdr {
		crf--
		reasons = append(reasons, "HDR源-1")
	}
	if fps > 60 {
		crf--
		reasons = append(reasons, "高帧率-1")
	}

	// 源码率相对分辨率是否充裕:每像素每帧比特数(bpp)
	if bpp, ok := sourceBitsPerPixel(gInfo, outW, outH, fps); ok {
		switch {
		case bpp < 0.035 && isModernCodec(vInfo.Format):
			// 源本身已被压得很狠,再按基准 CRF 压一次会叠加块效应
			crf--
			reasons = append(reasons, fmt.Sprintf("源码率偏低(bpp=%.3f)-1", bpp))
		case bpp > 0.25:
			// 源码率充足,可以放心压得更小
			crf++
			reasons = append(reasons, fmt.Sprintf("源码率充足(bpp=%.3f)+1", bpp))
		}
	}

	if crf < 18 {
		crf = 18
	}
	if crf > 28 {
		crf = 28
	}

	// psy-rdoq 过高会把平坦区域的残差放大成"脏块",收敛到温和区间;
	// SAO 保持默认开启(它对抑制色带有效),这里不做关闭
	x265Params := "aq-mode=3:aq-strength=1.0:psy-rd=1.5:psy-rdoq=1.0:rdoq-level=1"
	if limit > 0 {
		x265Params += ":pools=" + strconv.Itoa(limit)
	}

	log.Printf("编码参数推导:%s;像素格式%s,CRF%d\n", strings.Join(reasons, ","), pixFmt, crf)
	return x265EncodeProfile{PixFmt: pixFmt, CRF: strconv.Itoa(crf), X265Params: x265Params}
}

// h265BaseCRF 按输出分辨率短边给出基准 CRF:分辨率越高,单位面积的压缩压力越小,可以略放松
func h265BaseCRF(shortSide int) int {
	switch {
	case shortSide >= 2160:
		return 23
	case shortSide >= 1080:
		return 22
	case shortSide >= 720:
		return 23
	case shortSide >= 480:
		return 24
	default:
		return 25
	}
}

// isHDRTransfer 判断色彩传输特性是否为 HDR(PQ / HLG)
func isHDRTransfer(transfer string) bool {
	t := strings.ToLower(transfer)
	return strings.Contains(t, "2084") || strings.Contains(t, "hlg") || strings.Contains(t, "arib")
}

// isModernCodec 判断源编码是否与 H.265 效率可比,只有这类源的低码率才意味着"已被压过头"
func isModernCodec(format string) bool {
	switch strings.ToUpper(strings.TrimSpace(format)) {
	case "AVC", "HEVC", "AV1", "VP9":
		return true
	}
	return false
}

// sourceBitsPerPixel 用总码率与输出分辨率估算每像素每帧比特数,用于判断源码率是否充裕
func sourceBitsPerPixel(gInfo FastMediaInfo.General, width, height int, fps float64) (float64, bool) {
	if width <= 0 || height <= 0 || fps <= 0 {
		return 0, false
	}
	bitrate := atofOrZero(gInfo.OverallBitRate)
	if bitrate <= 0 {
		// 总码率缺失时用文件大小与时长回退
		size := atofOrZero(gInfo.FileSize)
		duration := atofOrZero(gInfo.Duration)
		if size <= 0 || duration <= 0 {
			return 0, false
		}
		bitrate = size * 8 / duration
	}
	return bitrate / (float64(width) * float64(height) * fps), true
}

// smallerThanSource 判断重编码结果是否比源文件小,仅用于告警:
// 低码率的老 H.264 转成 H.265 后体积可能反而变大,但转换的首要目的是统一编码格式,因此不阻塞替换
func smallerThanSource(src, dst string) bool {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return true
	}
	dstInfo, err := os.Stat(dst)
	if err != nil {
		return true
	}
	return dstInfo.Size() < srcInfo.Size()
}

func atoiOrZero(s string) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return v
}

func atofOrZero(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0
	}
	return v
}

/*
保持原容器格式重编码视频文件(MKV保持MKV,MP4保持MP4),视频流使用libx265重编码,
编码参数由 buildH265StreamArgs 统一生成;是否跳过由同一处判断,不再单独预检
limit 控制 FFmpeg 可使用的 CPU 线程数,填几就是几;填 0 时同样传 0,由 FFmpeg 自行使用全部线程
*/
func ReEncode2H265KeepContainer(src string, fhd, force bool, limit int) (success bool) {
	return reencode2H265KeepContainer(src, fhd, force, limit, false)
}

// reencode2H265KeepContainer 供需要指定是否补帧的同容器入口复用.
func reencode2H265KeepContainer(src string, fhd, force bool, limit int, interpolate60FPS bool) bool {
	// finalExt 为空表示保持源扩展名
	return reencodeH265(src, fhd, force, limit, "", h265ArgsOptions{
		Container:        strings.ToLower(filepath.Ext(src)),
		Preset:           "slow",
		Interpolate60FPS: interpolate60FPS,
	})
}

func isH265(vInfo FastMediaInfo.Video) bool {
	if vInfo.Format == "HEVC" {
		return true
	} else {
		log.Printf("视频格式为:%s\n", vInfo.Format)
	}
	return false

}
func hasTag(vInfo FastMediaInfo.Video) bool {
	if vInfo.CodecID == "hvc1" {
		return true
	}
	return false

}

/*
最终转换视频文件为带hvc1标签的MP4文件
*/
func Convert2SmallerH265MP4(src string, fhd, force bool) {
	// 该入口刻意压得更狠:preset 更快、CRF 固定 28,其余参数仍走公共函数
	reencodeH265(src, fhd, force, 0, ".mp4", h265ArgsOptions{Container: ".mp4", Preset: "fast", CRF: "28"})
}

func overFHD(vInfo FastMediaInfo.Video) bool {
	height, err := strconv.Atoi(vInfo.Height)
	if err != nil {
		return false
	}
	width, err := strconv.Atoi(vInfo.Width)
	if err != nil {
		return false
	}

	if height > 1920 || width > 1920 {
		log.Printf("高度为%s,宽度为%s\n", vInfo.Height, vInfo.Width)
		return true
	}
	return false
}

// checkOutputFileValid 检查输出文件是否有效(非0字节)
// 如果文件大小为0,说明FFmpeg实际执行失败但未返回错误码
func checkOutputFileValid(dst string) {
	dstInfo, err := os.Stat(dst)
	if err != nil {
		log.Fatalf("无法获取目标文件信息:%v\n", err)
	}
	if dstInfo.Size() == 0 {
		log.Printf("错误:转换后的文件大小为0字节,说明FFmpeg执行失败但未返回错误码\n")
		log.Printf("目标文件: %s\n", dst)
		panic(fmt.Sprintf("FFmpeg转换失败:输出文件 %s 大小为0字节", dst))
	}
}

/*
最终转换视频文件为aac音频全部字幕流带hvc1标签的MKV文件
*/
func CloneMkv2H265(src string) {
	if strings.ToLower(filepath.Ext(src)) != ".mkv" {
		log.Printf("文件格式不是mkv,请检查文件:%s\n", src)
		return
	}
	// MKV 默认总是按 FHD 检查缩放,其余与 ConvertMKV2H265 完全一致
	reencodeH265(src, true, false, 0, ".mkv", h265ArgsOptions{Container: ".mkv", Preset: "medium", CRF: "28"})
}

/*
*
快速转换视频文件为标准H264(avc)视频
*/
func FastConvertVideo2StandAvc(src string) {
	mi := FastMediaInfo.GetStandMediaInfo(src)
	if mi.Video.Format == "AVC" || mi.Video.Format == "HEVC" {
		if strings.ToLower(filepath.Ext(src)) != ".mp4" {
			log.Printf("文件已经转换过:%s\n", src)
			return
		}
	}

	tmp_name := strings.Replace(src, filepath.Ext(src), "_fast.mp4", 1)
	args := []string{"-i", src}
	args = append(args, "-c:v", "libx264")
	args = append(args, "-preset", "fast")
	args = append(args, "-crf", "23")          // CRF 23 是 x264 的默认值,在画质和文件大小之间取得平衡
	args = append(args, "-pix_fmt", "yuv420p") // 确保兼容性
	args = append(args, "-c:a", "libopus")
	args = append(args, "-b:a", "160k")
	args = append(args, "-application", "audio")
	args = append(args, "-af", opusStereoDownmix)
	args = append(args, "-map_chapters", "-1")
	args = append(args, tmp_name)
	cmd := exec.Command("ffmpeg", args...)
	log.Printf("开始执行命令:%s\n", cmd.String())
	if err := stand.ExecCommandWithBar(cmd, src); err != nil {
		log.Printf("转换失败:%v\n", err)
		return
	}
	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(tmp_name)
	if err := os.Remove(src); err != nil {
		log.Fatalf("删除源文件失败:%v\n", err)
	}
	// 临时文件改名为最终文件名,保持与其它转码函数一致的行为
	if err := os.Rename(tmp_name, replaceExt(src, ".mp4")); err != nil {
		log.Fatalf("重命名文件失败:%v\n", err)
	}
}

/*
快速转换错误(包括不是电影 不带特效字幕的视频)的mkv文件
*/
func FastConvertMkv(src string) {
	if strings.ToLower(filepath.Ext(src)) != ".mkv" {
		log.Printf("文件格式不是mkv,请检查文件:%s\n", src)
		return
	}
	var cmd *exec.Cmd
	mp4 := strings.Replace(src, filepath.Ext(src), ".mp4", 1)
	args := []string{"-i", src}
	args = append(args, "-c:v", "copy")
	args = append(args, "-c:a", "copy")
	args = append(args, "-map_chapters", "-1")
	args = append(args, mp4)
	cmd = exec.Command("ffmpeg", args...)
	log.Printf("开始执行命令:%s\n", cmd.String())
	if err := stand.ExecCommandWithBar(cmd, src); err != nil {
		log.Printf("转换失败:%v\n", err)
		return
	}
	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(mp4)
	if err := os.Remove(src); err != nil {
		log.Fatalf("删除源文件失败:%v\n", err)
	}
}
func MergeMp4WithSameNameSrt(video, srt string) error {
	//ffmpeg -i input.mp4 -vf "subtitles=subtitle.srt" output.mp4
	var cmd *exec.Cmd
	args := []string{"-i", video}
	args = append(args, "-vf", "subtitles="+srt)
	args = append(args, "-c:v", "libx265")
	args = append(args, "-tag:v", "hvc1")
	args = append(args, "-c:a", "aac")
	output := strings.Replace(srt, filepath.Ext(srt), "_subInside.mp4", 1)
	args = append(args, output)
	cmd = exec.Command("ffmpeg", args...)
	log.Printf("当前生成的内嵌字幕的命令是:%v\n", cmd.String())
	if err := stand.ExecCommandWithBar(cmd, video); err != nil {
		log.Printf("内嵌字幕失败:%v\n", err)
		return err
	}
	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(output)
	return nil
}

const (
	ToRight = "ClockWise90"
	ToLeft  = "ClockWise270"
)

func RotateVideo(src string, direction string) {
	var (
		cmd  *exec.Cmd
		args []string
	)
	tmp_name := strings.Replace(src, filepath.Ext(src), "_rotate.mp4", 1)
	args = append(args, "-i", src)
	switch direction {
	case ToRight:
		args = append(args, "-vf", "transpose=1")
	case ToLeft:
		args = append(args, "-vf", "transpose=2")
	default:
		log.Printf("请输入正确的旋转方向:%s\n", direction)
		return
	}
	if hasEncoder(encoderNVENC) {
		// NVIDIA NVENC: 使用高质量预设,CRF模式保持画质
		args = append(args, "-c:v", "h264_nvenc")
		args = append(args, "-preset", "p5") // slow预设,质量与速度平衡
		args = append(args, "-rc", "vbr")    // 可变比特率
		args = append(args, "-cq", "18")     // 恒定质量等级,18为高质量
		args = append(args, "-b:v", "0")     // 不限制最大比特率
	} else if hasEncoder(encoderQSV) {
		// Intel QSV: 使用ICQ模式获得最佳质量
		args = append(args, "-c:v", "h264_qsv")
		args = append(args, "-global_quality", "18")   // ICQ质量等级,18为高质量
		args = append(args, "-look_ahead", "1")        // 启用前瞻分析
		args = append(args, "-look_ahead_depth", "40") // 前瞻深度
	} else if hasEncoder(encoderAMF) {
		// AMD AMF: 使用质量优先预设
		args = append(args, "-c:v", "h264_amf")
		args = append(args, "-quality", "quality") // 质量优先模式
		args = append(args, "-qp_i", "18")         // I帧量化参数
		args = append(args, "-qp_p", "20")         // P帧量化参数
		args = append(args, "-qp_b", "22")         // B帧量化参数
	} else {
		// CPU软件编码 libx264: 使用slow预设和CRF 18
		args = append(args, "-c:v", "libx264")
		args = append(args, "-preset", "slow")     // slow预设,质量与压缩率平衡
		args = append(args, "-crf", "18")          // CRF 18,视觉无损级别
		args = append(args, "-pix_fmt", "yuv420p") // 标准像素格式
	}
	args = append(args, "-tag:v", "avc1")
	args = append(args, "-c:a", "libopus")
	args = append(args, "-b:a", "160k")
	args = append(args, "-application", "audio")
	args = append(args, "-af", opusStereoDownmix)
	args = append(args, "-map_chapters", "-1")
	args = append(args, tmp_name)
	cmd = exec.Command("ffmpeg", args...)
	log.Printf("开始执行命令:%s\n", cmd.String())
	if err := stand.ExecCommandWithBar(cmd, src); err != nil {
		log.Printf("旋转失败:%v\n", err)
		return
	}
	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(tmp_name)
	/*
		1. 删除旧文件
		2. 临时文件改为旧文件的文件名
	*/
	if err := os.Remove(src); err != nil {
		log.Printf("删除源文件失败:%v\n", err)
	} else {
		if err := os.Rename(tmp_name, strings.Replace(src, filepath.Ext(src), ".mp4", 1)); err != nil {
			log.Printf("重命名文件失败:%v\n", err)
		}
	}
}

/*
视频文件提取为同名aac音频
*/func ExtractAudioFromVideo(src string) {
	var cmd *exec.Cmd
	args := []string{"-i", src}
	args = append(args, "-c:a", "aac")
	args = append(args, "-vn")
	aacFile := strings.Replace(src, filepath.Ext(src), ".aac", 1)
	args = append(args, aacFile)
	cmd = exec.Command("ffmpeg", args...)
	log.Printf("开始执行命令:%s\n", cmd.String())
	if err := stand.ExecCommandWithBar(cmd, src); err != nil {
		log.Printf("提取音频失败:%v\n", err)
		return
	}
	// 检查提取的音频文件是否为0字节
	checkOutputFileValid(aacFile)
	os.Remove(src)
}

/*
专门为大疆直接转换tf卡上的视频设计的方法
*/
func DjiVideoConvert(src, dst string) {
	var (
		cmd  *exec.Cmd
		args []string
	)
	args = append(args, "-i", src)
	args = append(args, "-c:v", "libx265")
	args = append(args, "-tag:v", "hvc1")
	args = append(args, "-c:a", "libopus")
	args = append(args, "-b:a", "160k")
	args = append(args, "-application", "audio")
	args = append(args, "-af", opusStereoDownmix)
	// 大疆素材通常无字幕流;若检测到字幕流则字幕轨原样(copy)保留,不转码也不丢弃
	args = appendSubtitleCopyArgs(args, src)
	args = append(args, "-map_chapters", "-1")
	args = append(args, dst)
	cmd = exec.Command("ffmpeg", args...)
	log.Printf("开始执行命令:%s\n", cmd.String())
	if err := stand.ExecCommandWithBar(cmd, src); err != nil {
		log.Printf("转换失败:%v\n", err)
		return
	}
	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(dst)
}

// ffmpegEncoders 缓存 ffmpeg -encoders 的输出,避免每个编码器判断都重新启动一次进程
var (
	ffmpegEncodersOnce sync.Once
	ffmpegEncoders     string
)

// hasEncoder 判断当前 FFmpeg 构建是否包含指定编码器
func hasEncoder(name string) bool {
	ffmpegEncodersOnce.Do(func() {
		output, err := exec.Command("ffmpeg", "-encoders").CombinedOutput()
		if err != nil {
			log.Printf("读取 ffmpeg 编码器列表失败:%v\n", err)
			return
		}
		ffmpegEncoders = string(output)
	})
	return strings.Contains(ffmpegEncoders, name)
}

// 硬件编码器名称,NVENC / QSV / AMF 三者取第一个可用的
const (
	encoderNVENC = "h264_nvenc"
	encoderQSV   = "h264_qsv"
	encoderAMF   = "h264_amf"
)
