import {useEffect, useRef, useState} from 'react'
import {VStack} from '@astryxdesign/core/Layout'
import {Text} from '@astryxdesign/core/Text'
import {Banner} from '@astryxdesign/core/Banner'
import {Dialog} from '@astryxdesign/core/Dialog'
import {DialogHeader} from '@astryxdesign/core/Dialog'
import {Lightbox} from '@astryxdesign/core/Lightbox'
import {CodeBlock} from '@astryxdesign/core/CodeBlock'
import {SegmentedControl, SegmentedControlItem} from '@astryxdesign/core/SegmentedControl'
import {PLAYBACK_RATES, playbackRateFor, type PlaybackValue} from '../preview-kind'
import {openPreview, releasePreview, type DiskFile, type PreviewSource} from '../session'

export default function PreviewPane({
  token,
  file,
  onClose,
}: {
  token: string
  file: DiskFile
  onClose: () => void
}) {
  const [source, setSource] = useState<PreviewSource | null>(null)
  const [rate, setRate] = useState<PlaybackValue>('1')
  const mediaRef = useRef<HTMLMediaElement | null>(null)

  useEffect(() => {
    let cancelled = false
    let current: PreviewSource | null = null
    setSource(null)
    setRate('1')
    void openPreview(token, file).then((next) => {
      if (cancelled) {
        releasePreview(next)
        return
      }
      current = next
      setSource(next)
    })
    return () => {
      cancelled = true
      releasePreview(current)
    }
  }, [file, token])

  useEffect(() => {
    const node = mediaRef.current
    if (!node) {
      return
    }
    node.playbackRate = playbackRateFor(rate)
  }, [rate, source])

  useEffect(() => {
    return () => {
      document.querySelectorAll('[data-astryx-live-region]').forEach((node) => node.remove())
    }
  }, [])

  if (source?.kind === 'image') {
    return (
      <Lightbox
        isOpen
        onOpenChange={(isOpen) => {
          if (!isOpen) {
            onClose()
          }
        }}
        hasZoom
        media={{src: source.src, alt: file.name, type: 'image'}}
        data-preview-kind="image"
      />
    )
  }

  const bindMedia = (node: HTMLMediaElement | null) => {
    mediaRef.current = node
    if (node) {
      node.playbackRate = playbackRateFor(rate)
    }
  }

  const speeds = (
    <SegmentedControl
      label="播放速度"
      layout="fill"
      size="sm"
      value={rate}
      onChange={(value) => setRate(value as PlaybackValue)}
      data-playback-rate={rate}
    >
      {PLAYBACK_RATES.map((item) => (
        <SegmentedControlItem key={item.value} value={item.value} label={item.label} />
      ))}
    </SegmentedControl>
  )

  let body = <Text type="body">正在打开</Text>
  if (source?.kind === 'error') {
    body = <Banner status="error" title="预览没有打开。" container="section" />
  }
  if (source?.kind === 'unsupported') {
    body = (
      <Banner
        status="info"
        container="section"
        title="这个文件不能在页面里直接打开。"
        description="下载仍可从文件列表进行。这次预览只打开浏览器能直接显示的图片、PDF、纯文本、MP4、MP3 和 WAV。"
      />
    )
  }
  if (source?.kind === 'video') {
    body = (
      <VStack gap={4}>
        <video
          key={source.src}
          src={source.src}
          controls
          autoPlay
          playsInline
          aria-label={file.name}
          data-preview-kind="video"
          style={{width: '100%', maxHeight: '60vh'}}
          onLoadedMetadata={(event) => {
            event.currentTarget.playbackRate = playbackRateFor(rate)
          }}
          ref={bindMedia}
        />
        {speeds}
      </VStack>
    )
  }
  if (source?.kind === 'audio') {
    body = (
      <VStack gap={4}>
        <audio
          key={source.src}
          src={source.src}
          controls
          autoPlay
          aria-label={file.name}
          data-preview-kind="audio"
          style={{width: '100%'}}
          onLoadedMetadata={(event) => {
            event.currentTarget.playbackRate = playbackRateFor(rate)
          }}
          ref={bindMedia}
        />
        {speeds}
      </VStack>
    )
  }
  if (source?.kind === 'pdf') {
    body = (
      <iframe
        title={file.name}
        src={source.src}
        data-preview-kind="pdf"
        style={{width: '100%', height: '70vh', border: 'none'}}
      />
    )
  }
  if (source?.kind === 'text') {
    body = (
      <VStack gap={3}>
        {source.truncated ? (
          <Banner status="info" container="section" title="只显示前 256KB。" />
        ) : null}
        <CodeBlock
          code={source.text}
          language="plaintext"
          hasLineNumbers={false}
          hasCopyButton={false}
          hasLanguageLabel={false}
          data-preview-kind="text"
        />
      </VStack>
    )
  }

  return (
    <Dialog
      isOpen
      onOpenChange={(isOpen) => {
        if (!isOpen) {
          onClose()
        }
      }}
      variant="fullscreen"
      padding={4}
      purpose="info"
      data-preview-kind={
        source?.kind === 'video' || source?.kind === 'audio' || source?.kind === 'pdf' || source?.kind === 'text'
          ? undefined
          : (source?.kind ?? 'loading')
      }
    >
      <DialogHeader title={file.name} />
      {body}
    </Dialog>
  )
}
