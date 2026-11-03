package archive

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zhangyiming748/FastMediaInfo"
	"github.com/zhangyiming748/stand"
)

// opusStereoDownmix libopus 只支持有限的声道布局(如 5.1(side) 等非标布局会报 Invalid channel layout),
// 通过 pan 滤镜显式降级为立体声,表达式中不存在的声道自动按 0 处理,不影响原有的立体声/单声道输入
const opusStereoDownmix = "pan=stereo|c0=FL+0.5*FC+0.5*BL+0.5*SL|c1=FR+0.5*FC+0.5*BR+0.5*SR"

// 转换mkv文件为h265格式,但保留全部的音频轨,字幕轨
// ffmpeg -i .\天将雄狮.Dragon.Blade.2015.BluRay.1080p.x265.10bit.MNHD-FRDS.mkv -map 0 -c:v libx265 -c:a aac -tag:v hvc1 -c:s copy 天将雄狮.mkv
func ConvertMKV2H265(src string, fhd bool) {
	mi := FastMediaInfo.GetStandMediaInfo(src)
	vInfo := mi.Video
	var cmd *exec.Cmd
	args := []string{"-i", src}
	dst := replaceExt(src, "_tmp.mkv")

	log.Printf("处理视频文件:%s\n", src)
	args = append(args, "-map", "0")
	args = append(args, "-c:v", "libx265")
	args = append(args, "-tag:v", "hvc1")
	args = append(args, "-c:a", "libopus")
	args = append(args, "-b:a", "160k")
	args = append(args, "-application", "audio")
	args = append(args, "-af", opusStereoDownmix)
	args = append(args, "-c:s", "copy")
	if fhd {
		if overFHD(vInfo) {
			args = append(args, "-vf", "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2")
		}
	}
	args = append(args, dst)
	cmd = exec.Command("ffmpeg", args...)
	log.Printf("开始执行命令:%s\n", cmd.String())
	err := stand.ExecCommandWithBar(cmd, src)
	if err != nil {
		log.Printf("转换失败:%v\n", err)
		return
	}

	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(dst)
	//在这里添加一个功能,判断源文件和转换后的文件大小,源文件通常会大于转换后的文件所以用源文件的大小减去目标文件大小,之后用fmt.Sprintf打印出差值,单位为MB,保留三位小数
	diffSize(src, dst)
	// 如果是 WMV 文件,不删除源文件,直接返回
	if strings.ToLower(filepath.Ext(src)) == ".wmv" {
		log.Printf("WMV 文件已转换,保留原始文件: %s\n", src)
		return
	}
	// 先尝试删除源文件
	if err := os.Remove(src); err != nil {
		log.Printf("删除源文件失败:%v\t尝试重命名源文件,添加 should_be_deleted\n", err)
		//尝试重命名源文件,添加 should_be_deleted
		nName := replaceExt(src, ".should_be_deleted")
		if err := os.Rename(src, nName); err != nil {
			log.Fatalf("重命名文件失败:%v\n", err)
		}
	}
	// 源文件删除成功后,等待短暂时间确保文件句柄完全释放
	time.Sleep(100 * time.Millisecond)
	// 尝试重命名
	src = replaceExt(src, ".mkv")
	if err := os.Rename(dst, src); err != nil {
		log.Fatalf("重命名文件失败:%v\n", err)
	}
}

/*
最终转换视频文件为带hvc1标签的MP4文件 mkv除外
limit 控制 FFmpeg 可使用的 CPU 线程数,填几就是几;填 0 时同样传 0,由 FFmpeg 自行使用全部线程
*/
func Convert2H265(src string, fhd, force bool, limit int) {
	if strings.ToLower(filepath.Ext(src)) == ".mkv" {
		log.Printf("检测到mkv文件:%s,使用mkv逻辑单独处理", src)
		ReEncode2H265KeepContainer(src, fhd, force, limit)
		return
	}
	mi := FastMediaInfo.GetStandMediaInfo(src)
	vInfo := mi.Video
	var cmd *exec.Cmd
	// 输入侧 -threads 限制解码线程,0 表示自动;filter_threads 限制滤镜线程(x265 编码器线程需通过 pools 控制)
	args := []string{"-threads", strconv.Itoa(limit)}
	if limit > 0 {
		args = append(args, "-filter_threads", strconv.Itoa(limit))
	}
	args = append(args, "-i", src)
	dst := replaceExt(src, "_tmp.mp4")

	// 优先检查分辨率是否需要转换
	needsResize := fhd && overFHD(vInfo)

	// HEVC编码且确实由libx265编码器产出时才跳过/仅补hvc1标签;
	// 即使是HEVC,只要是硬件编码器(NVENC/QSV/AMF/VideoToolbox等)或非libx265产出,也走下方libx265重编码分支
	if isH265(vInfo) && isEncodedByLibx265(src) && filepath.Ext(src) == ".mp4" {
		if hasTag(vInfo) && !needsResize {
			log.Printf("跳过已经是h265编码并且带有hvc1标签且分辨率符合要求的视频文件:%s\n", src)
			return
		}
		if needsResize {
			log.Printf("处理HEVC编码带有hvc1标签但分辨率超标的视频文件:%s\n", src)
		} else {
			log.Printf("处理HEVC编码但是不带有hvc1标签的视频文件:%s\n", src)
		}
		args = append(args, "-c:v", "copy", "-c:a", "copy", "-tag:v", "hvc1")
		if needsResize {
			args = append(args, "-vf", "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2")
		}
	} else {
		if isH265(vInfo) {
			log.Printf("视频是HEVC编码但非libx265编码器产出,使用libx265重新编码:%s\n", src)
		} else {
			log.Printf("处理不是HEVC编码的视频文件:%s\n", src)
		}
		args = append(args, "-c:v", "libx265")
		args = append(args, "-tag:v", "hvc1")
		args = append(args, "-c:a", "libopus")
		args = append(args, "-b:a", "160k")
		args = append(args, "-application", "audio")
		args = append(args, "-af", opusStereoDownmix)
		args = append(args, "-preset", "slow")
		args = append(args, "-crf", "24") // H.265的CRF 24在画质和大小之间取得良好平衡
		// 根据源视频位深自动选择像素格式,避免不必要的10-bit转换
		args = append(args, "-pix_fmt", "yuv420p")
		// x265 自己的线程池不受 ffmpeg -threads 约束,必须用 pools 显式限制;limit 为 0 时保持自动
		x265Params := "aq-mode=3:aq-strength=1.2:psy-rd=2.0:psy-rdoq=2.0:rdoq-level=1"
		if limit > 0 {
			x265Params += ":pools=" + strconv.Itoa(limit)
		}
		args = append(args, "-x265-params", x265Params) // 优化的心理视觉参数
		if needsResize {
			args = append(args, "-vf", "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2")
		}
	}
	// 如果视频带字幕流,字幕轨原样(copy)保留,不转码也不丢弃
	args = appendSubtitleCopyArgs(args, src)
	// 输出侧 -threads 限制编码器线程,0 表示由 FFmpeg 自行使用全部线程
	args = append(args, "-threads", strconv.Itoa(limit))
	args = append(args, "-map_chapters", "-1")
	if force {
		args = append(args, "-y")
		log.Printf("强制覆盖输出文件:%s\n", dst)
	}
	args = append(args, dst)
	cmd = exec.Command("ffmpeg", args...)

	// 打印视频信息用于调试
	log.Printf("视频信息 - 格式:%s, 编码:%s, 分辨率:%sx%s, 帧率:%s, 帧数:%s\n",
		vInfo.Format, vInfo.CodecID, vInfo.Width, vInfo.Height, vInfo.FrameRate, vInfo.FrameCount)

	// 直接使用 ExecCommandWithBar 执行命令
	if err := stand.ExecCommandWithBar(cmd, src); err != nil {
		log.Printf("转换失败:%v\n", err)
		return
	}

	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(dst)

	//在这里添加一个功能,判断源文件和转换后的文件大小,源文件通常会大于转换后的文件所以用源文件的大小减去目标文件大小,之后用fmt.Sprintf打印出差值,单位为MB,保留三位小数
	diffSize(src, dst)
	// 如果是 WMV 文件,不删除源文件,直接返回
	if strings.ToLower(filepath.Ext(src)) == ".wmv" {
		log.Printf("WMV 文件已转换,保留原始文件: %s\n", src)
		return
	}
	// 先尝试删除源文件
	if err := os.Remove(src); err != nil {
		log.Printf("删除源文件失败:%v\t尝试重命名源文件,添加 should_be_deleted\n", err)
		//尝试重命名源文件,添加 should_be_deleted
		nName := replaceExt(src, ".should_be_deleted")
		if err := os.Rename(src, nName); err != nil {
			log.Fatalf("重命名文件失败:%v\n", err)
		}
	}
	// 源文件删除成功后,等待短暂时间确保文件句柄完全释放
	time.Sleep(100 * time.Millisecond)
	// 尝试重命名
	src = replaceExt(src, ".mp4")
	if err := os.Rename(dst, src); err != nil {
		log.Fatalf("重命名文件失败:%v\n", err)
	}
}

/*
最终转换视频文件为带hvc1标签的MP4文件
*/
func Convert2H265MP4(src string, fhd, force bool) (success bool) {
	mi := FastMediaInfo.GetStandMediaInfo(src)
	vInfo := mi.Video
	var cmd *exec.Cmd
	args := []string{"-i", src}
	dst := replaceExt(src, "_tmp.mp4")

	// 优先检查分辨率是否需要转换
	needsResize := fhd && overFHD(vInfo)

	// HEVC编码且确实由libx265编码器产出时才跳过/仅补hvc1标签;
	// 即使是HEVC,只要是硬件编码器(NVENC/QSV/AMF/VideoToolbox等)或非libx265产出,也走下方libx265重编码分支
	if isH265(vInfo) && isEncodedByLibx265(src) && filepath.Ext(src) == ".mp4" {
		if hasTag(vInfo) && !needsResize {
			log.Printf("跳过已经是h265编码并且带有hvc1标签且分辨率符合要求的视频文件:%s\n", src)
			return
		}
		if needsResize {
			log.Printf("处理HEVC编码带有hvc1标签但分辨率超标的视频文件:%s\n", src)
		} else {
			log.Printf("处理HEVC编码但是不带有hvc1标签的视频文件:%s\n", src)
		}
		args = append(args, "-c:v", "copy", "-c:a", "copy", "-tag:v", "hvc1")
		if needsResize {
			args = append(args, "-vf", "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2")
		}
	} else {
		if isH265(vInfo) {
			log.Printf("视频是HEVC编码但非libx265编码器产出,使用libx265重新编码:%s\n", src)
		} else {
			log.Printf("处理不是HEVC编码的视频文件:%s\n", src)
		}
		args = append(args, "-c:v", "libx265")
		args = append(args, "-tag:v", "hvc1")
		args = append(args, "-c:a", "libopus")
		args = append(args, "-b:a", "160k")
		args = append(args, "-application", "audio")
		args = append(args, "-af", opusStereoDownmix)
		args = append(args, "-preset", "slow")
		args = append(args, "-crf", "24") // H.265的CRF 24在画质和大小之间取得良好平衡
		// 根据源视频位深自动选择像素格式,避免不必要的10-bit转换
		args = append(args, "-pix_fmt", "yuv420p")
		args = append(args, "-x265-params", "aq-mode=3:aq-strength=1.2:psy-rd=2.0:psy-rdoq=2.0:rdoq-level=1") // 优化的心理视觉参数
		if needsResize {
			args = append(args, "-vf", "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2")
		}
	}
	// 如果视频带字幕流,字幕轨原样(copy)保留,不转码也不丢弃
	args = appendSubtitleCopyArgs(args, src)
	args = append(args, "-map_chapters", "-1")
	if force {
		args = append(args, "-y")
		log.Printf("强制覆盖输出文件:%s\n", dst)
	}
	args = append(args, dst)
	cmd = exec.Command("ffmpeg", args...)

	// 打印视频信息用于调试
	log.Printf("视频信息 - 格式:%s, 编码:%s, 分辨率:%sx%s, 帧率:%s, 帧数:%s\n",
		vInfo.Format, vInfo.CodecID, vInfo.Width, vInfo.Height, vInfo.FrameRate, vInfo.FrameCount)

	if err := stand.ExecCommandWithBar(cmd, src); err != nil {
		log.Printf("转换失败:%v\n", err)
		return
	}

	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(dst)

	//在这里添加一个功能,判断源文件和转换后的文件大小,源文件通常会大于转换后的文件所以用源文件的大小减去目标文件大小,之后用fmt.Sprintf打印出差值,单位为MB,保留三位小数
	diffSize(src, dst)
	// 如果是 WMV 文件,不删除源文件,直接返回
	if strings.ToLower(filepath.Ext(src)) == ".wmv" {
		log.Printf("WMV 文件已转换,保留原始文件: %s\n", src)
		return
	}
	// 先尝试删除源文件
	if err := os.Remove(src); err != nil {
		log.Printf("删除源文件失败:%v\t尝试重命名源文件,添加 should_be_deleted\n", err)
		//尝试重命名源文件,添加 should_be_deleted
		nName := replaceExt(src, ".should_be_deleted")
		if err := os.Rename(src, nName); err != nil {
			log.Fatalf("重命名文件失败:%v\n", err)
		}
	}
	// 源文件删除成功后,等待短暂时间确保文件句柄完全释放
	time.Sleep(100 * time.Millisecond)
	// 尝试重命名
	src = replaceExt(src, ".mp4")
	if err := os.Rename(dst, src); err != nil {
		log.Fatalf("重命名文件失败:%v\n", err)
	}
	return true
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

/*
保持原容器格式重编码视频文件(MKV保持MKV,MP4保持MP4),视频流使用libx265重编码,
编码参数与Convert2H265MP4保持一致;如果检测到原视频已经是libx265编码则跳过重编码
limit 控制 FFmpeg 可使用的 CPU 线程数,填几就是几;填 0 时同样传 0,由 FFmpeg 自行使用全部线程
*/
func ReEncode2H265KeepContainer(src string, fhd, force bool, limit int) (success bool) {
	mi := FastMediaInfo.GetStandMediaInfo(src)
	vInfo := mi.Video

	// 已经是libx265编码则跳过重编码流程
	if isEncodedByLibx265(src) {
		log.Printf("视频已是libx265编码,跳过重编码:%s\n", src)
		return
	}
	log.Printf("视频非libx265编码,开始重编码:%s\n", src)

	ext := filepath.Ext(src)
	dst := strings.Replace(src, ext, "_tmp"+ext, 1)
	// 输入侧 -threads 限制解码线程,0 表示自动;filter_threads 限制滤镜线程(x265 编码器线程需通过 pools 控制)
	args := []string{"-threads", strconv.Itoa(limit)}
	if limit > 0 {
		args = append(args, "-filter_threads", strconv.Itoa(limit))
	}
	args = append(args, "-i", src)

	// 带字幕流时字幕轨必须原样(copy)保留,不做任何转码/丢弃
	if strings.ToLower(ext) == ".mkv" {
		// MKV容器支持任意字幕格式,-map 0保留全部音频轨、字幕轨
		args = append(args, "-map", "0")
		args = append(args, "-c:s", "copy")
	} else {
		// 其他容器(如MP4)默认只选择一条流,检测到字幕流时显式映射全部流并copy字幕轨
		args = appendSubtitleCopyArgs(args, src)
	}

	args = append(args, "-c:v", "libx265")
	args = append(args, "-tag:v", "hvc1")
	args = append(args, "-c:a", "libopus")
	args = append(args, "-b:a", "160k")
	args = append(args, "-application", "audio")
	args = append(args, "-af", opusStereoDownmix)
	args = append(args, "-preset", "slow")
	args = append(args, "-crf", "24") // H.265的CRF 24在画质和大小之间取得良好平衡
	// 根据源视频位深自动选择像素格式,避免不必要的10-bit转换
	args = append(args, "-pix_fmt", "yuv420p")
	// x265 自己的线程池不受 ffmpeg -threads 约束,必须用 pools 显式限制;limit 为 0 时保持自动
	x265Params := "aq-mode=3:aq-strength=1.2:psy-rd=2.0:psy-rdoq=2.0:rdoq-level=1"
	if limit > 0 {
		x265Params += ":pools=" + strconv.Itoa(limit)
	}
	args = append(args, "-x265-params", x265Params) // 优化的心理视觉参数
	if fhd && overFHD(vInfo) {
		args = append(args, "-vf", "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2")
	}
	// 限制 FFmpeg 可使用的 CPU 线程数,0 表示由 FFmpeg 自行使用全部线程
	args = append(args, "-threads", strconv.Itoa(limit))
	args = append(args, "-map_chapters", "-1")
	if force {
		args = append(args, "-y")
		log.Printf("强制覆盖输出文件:%s\n", dst)
	}
	args = append(args, dst)
	cmd := exec.Command("ffmpeg", args...)

	// 打印视频信息用于调试
	log.Printf("视频信息 - 格式:%s, 编码:%s, 分辨率:%sx%s, 帧率:%s, 帧数:%s\n",
		vInfo.Format, vInfo.CodecID, vInfo.Width, vInfo.Height, vInfo.FrameRate, vInfo.FrameCount)

	if err := stand.ExecCommandWithBar(cmd, src); err != nil {
		log.Printf("转换失败:%v\n", err)
		return
	}

	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(dst)

	//在这里添加一个功能,判断源文件和转换后的文件大小,源文件通常会大于转换后的文件所以用源文件的大小减去目标文件大小,之后用fmt.Sprintf打印出差值,单位为MB,保留三位小数
	diffSize(src, dst)
	// 如果是 WMV 文件,不删除源文件,直接返回
	if strings.ToLower(ext) == ".wmv" {
		log.Printf("WMV 文件已转换,保留原始文件: %s\n", src)
		return
	}
	// 先尝试删除源文件
	if err := os.Remove(src); err != nil {
		log.Printf("删除源文件失败:%v\t尝试重命名源文件,添加 should_be_deleted\n", err)
		//尝试重命名源文件,添加 should_be_deleted
		nName := strings.Replace(src, ext, ".should_be_deleted", 1)
		if err := os.Rename(src, nName); err != nil {
			log.Fatalf("重命名文件失败:%v\n", err)
		}
	}
	// 源文件删除成功后,等待短暂时间确保文件句柄完全释放
	time.Sleep(100 * time.Millisecond)
	// 容器格式未改变,直接把临时文件改回原文件名
	if err := os.Rename(dst, src); err != nil {
		log.Fatalf("重命名文件失败:%v\n", err)
	}
	return true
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
	mi := FastMediaInfo.GetStandMediaInfo(src)
	vInfo := mi.Video
	var cmd *exec.Cmd
	args := []string{"-i", src}
	dst := replaceExt(src, "_tmp.mp4")

	// 优先检查分辨率是否需要转换
	needsResize := fhd && overFHD(vInfo)

	// HEVC编码且确实由libx265编码器产出时才跳过/仅补hvc1标签;
	// 即使是HEVC,只要是硬件编码器(NVENC/QSV/AMF/VideoToolbox等)或非libx265产出,也走下方libx265重编码分支
	if isH265(vInfo) && isEncodedByLibx265(src) && filepath.Ext(src) == ".mp4" {
		if hasTag(vInfo) && !needsResize {
			log.Printf("跳过已经是h265编码并且带有hvc1标签且分辨率符合要求的视频文件:%s\n", src)
			return
		}
		if needsResize {
			log.Printf("处理HEVC编码带有hvc1标签但分辨率超标的视频文件:%s\n", src)
		} else {
			log.Printf("处理HEVC编码但是不带有hvc1标签的视频文件:%s\n", src)
		}
		args = append(args, "-c:v", "copy", "-c:a", "copy", "-tag:v", "hvc1")
		if needsResize {
			args = append(args, "-vf", "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2")
		}
	} else {
		if isH265(vInfo) {
			log.Printf("视频是HEVC编码但非libx265编码器产出,使用libx265重新编码:%s\n", src)
		} else {
			log.Printf("处理不是HEVC编码的视频文件:%s\n", src)
		}
		args = append(args, "-c:v", "libx265")
		args = append(args, "-tag:v", "hvc1")
		args = append(args, "-c:a", "libopus")
		args = append(args, "-b:a", "160k")
		args = append(args, "-application", "audio")
		args = append(args, "-af", opusStereoDownmix)
		args = append(args, "-preset", "fast")
		args = append(args, "-crf", "28") // H.265的CRF 24在画质和大小之间取得良好平衡
		// 根据源视频位深自动选择像素格式,避免不必要的10-bit转换
		args = append(args, "-pix_fmt", "yuv420p")
		if needsResize {
			args = append(args, "-vf", "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2")
		}
	}
	// 如果视频带字幕流,字幕轨原样(copy)保留,不转码也不丢弃
	args = appendSubtitleCopyArgs(args, src)
	args = append(args, "-map_chapters", "-1")
	if force {
		args = append(args, "-y")
		log.Printf("强制覆盖输出文件:%s\n", dst)
	}
	args = append(args, dst)
	cmd = exec.Command("ffmpeg", args...)

	// 打印视频信息用于调试
	log.Printf("视频信息 - 格式:%s, 编码:%s, 分辨率:%sx%s, 帧率:%s, 帧数:%s\n",
		vInfo.Format, vInfo.CodecID, vInfo.Width, vInfo.Height, vInfo.FrameRate, vInfo.FrameCount)

	if err := stand.ExecCommandWithBar(cmd, src); err != nil {
		log.Printf("转换失败:%v\n", err)
		return
	}

	// 检查转换后的文件是否为0字节,如果是则说明FFmpeg实际执行失败
	checkOutputFileValid(dst)

	//在这里添加一个功能,判断源文件和转换后的文件大小,源文件通常会大于转换后的文件所以用源文件的大小减去目标文件大小,之后用fmt.Sprintf打印出差值,单位为MB,保留三位小数
	diffSize(src, dst)
	// 如果是 WMV 文件,不删除源文件,直接返回
	if strings.ToLower(filepath.Ext(src)) == ".wmv" {
		log.Printf("WMV 文件已转换,保留原始文件: %s\n", src)
		return
	}
	// 先尝试删除源文件
	if err := os.Remove(src); err != nil {
		log.Printf("删除源文件失败:%v\t尝试重命名源文件,添加 should_be_deleted\n", err)
		//尝试重命名源文件,添加 should_be_deleted
		nName := replaceExt(src, ".should_be_deleted")
		if err := os.Rename(src, nName); err != nil {
			log.Fatalf("重命名文件失败:%v\n", err)
		}
	}
	// 源文件删除成功后,等待短暂时间确保文件句柄完全释放
	time.Sleep(100 * time.Millisecond)
	// 尝试重命名
	src = replaceExt(src, ".mp4")
	if err := os.Rename(dst, src); err != nil {
		log.Fatalf("重命名文件失败:%v\n", err)
	}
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
	mi := FastMediaInfo.GetStandMediaInfo(src)
	vInfo := mi.Video
	var cmd *exec.Cmd
	args := []string{"-i", src}
	dst := replaceExt(src, "_tmp.mkv")

	// 优先检查分辨率是否需要转换(MKV默认启用FHD检查)
	needsResize := overFHD(vInfo)

	// HEVC编码且确实由libx265编码器产出时才跳过/仅补hvc1标签;
	// 即使是HEVC,只要是硬件编码器(NVENC/QSV/AMF/VideoToolbox等)或非libx265产出,也走下方libx265重编码分支
	if isH265(vInfo) && isEncodedByLibx265(src) && strings.ToLower(filepath.Ext(src)) == ".mkv" {
		if hasTag(vInfo) && !needsResize {
			log.Printf("跳过已经是h265编码并且带有hvc1标签且分辨率符合要求的mkv视频文件:%s\n", src)
			return
		}
		if needsResize {
			log.Printf("处理HEVC编码带有hvc1标签但分辨率超标的mkv视频文件:%s\n", src)
		} else {
			log.Printf("处理HEVC编码但是不带有hvc1标签的视频文件:%s\n", src)
		}
		args = append(args, "-map", "0", "-c:v", "copy", "-c:a", "copy", "-c:s", "copy", "-tag:v", "hvc1")
		if needsResize {
			args = append(args, "-vf", "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2")
		}
	} else {
		if isH265(vInfo) {
			log.Printf("视频是HEVC编码但非libx265编码器产出,使用libx265重新编码:%s\n", src)
		} else {
			log.Printf("处理不是HEVC编码的视频文件:%s\n", src)
		}
		args = append(args, "-map", "0", "-c:v", "libx265", "-tag:v", "hvc1", "-c:s", "copy")
		args = append(args, "-c:a", "libopus")
		args = append(args, "-b:a", "160k")
		args = append(args, "-application", "audio")
		args = append(args, "-af", opusStereoDownmix)
		if needsResize {
			args = append(args, "-vf", "scale=if(gt(iw\\,ih)\\,iw*1080/ih\\,1920):if(gt(iw\\,ih)\\,1080\\,ih*1920/iw):-2")
		}
	}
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

	//在这里添加一个功能,判断源文件和转换后的文件大小,源文件通常会大于转换后的文件所以用源文件的大小减去目标文件大小,之后用fmt.Sprintf打印出差值,单位为MB,保留三位小数
	diffSize(src, dst)
	// 如果是 WMV 文件,不删除源文件,直接返回
	if strings.ToLower(filepath.Ext(src)) == ".wmv" {
		log.Printf("WMV 文件已转换,保留原始文件: %s\n", src)
		return
	}
	// 先尝试删除源文件
	if err := os.Remove(src); err != nil {
		log.Printf("删除源文件失败:%v\t尝试重命名源文件,添加 should_be_deleted\n", err)
		//尝试重命名源文件,添加 should_be_deleted
		nName := replaceExt(src, ".should_be_deleted")
		if err := os.Rename(src, nName); err != nil {
			log.Fatalf("重命名文件失败:%v\n", err)
		}
	}
	// 源文件删除成功后,等待短暂时间确保文件句柄完全释放
	time.Sleep(100 * time.Millisecond)
	// 尝试重命名
	src = replaceExt(src, ".mkv")
	if err := os.Rename(dst, src); err != nil {
		log.Fatalf("重命名文件失败:%v\n", err)
	}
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
	if hasNvidia() {
		// NVIDIA NVENC: 使用高质量预设,CRF模式保持画质
		args = append(args, "-c:v", "h264_nvenc")
		args = append(args, "-preset", "p5") // slow预设,质量与速度平衡
		args = append(args, "-rc", "vbr")    // 可变比特率
		args = append(args, "-cq", "18")     // 恒定质量等级,18为高质量
		args = append(args, "-b:v", "0")     // 不限制最大比特率
	} else if hasIntel() {
		// Intel QSV: 使用ICQ模式获得最佳质量
		args = append(args, "-c:v", "h264_qsv")
		args = append(args, "-global_quality", "18")   // ICQ质量等级,18为高质量
		args = append(args, "-look_ahead", "1")        // 启用前瞻分析
		args = append(args, "-look_ahead_depth", "40") // 前瞻深度
	} else if hasAMD() {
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
func hasNvidia() bool {
	// 检查FFmpeg是否支持NVIDIA NVENC H.264编码器
	cmd := exec.Command("ffmpeg", "-encoders")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return false
	}
	// 查找h264_nvenc编码器
	return strings.Contains(string(output), "h264_nvenc")
}

func hasIntel() bool {
	// 检查FFmpeg是否支持Intel QSV H.264编码器
	cmd := exec.Command("ffmpeg", "-encoders")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return false
	}
	// 查找h264_qsv编码器
	return strings.Contains(string(output), "h264_qsv")
}

func hasAMD() bool {
	// 检查FFmpeg是否支持AMD VCE H.264编码器
	cmd := exec.Command("ffmpeg", "-encoders")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return false
	}
	// 查找h264_amf编码器
	return strings.Contains(string(output), "h264_amf")
}
