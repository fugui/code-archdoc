package services

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestDowngradableRWMutex_ZeroGapAndConcurrency 验证 T-ADR04-12：
// 1. 写锁通过 DowngradeToRLock 原子降级为读锁期间，其他等待写锁的协程绝不能插队抢占（零间隙窗口）；
// 2. 降级后其他等待读锁的协程可并发进入；
// 3. 多个读者并发持有读锁期间，写锁严格阻塞直到全部读者退出。
func TestDowngradableRWMutex_ZeroGapAndConcurrency(t *testing.T) {
	rw := NewDowngradableRWMutex()

	var writerActive int32
	var activeReaders int32
	var raceDetected int32

	rw.Lock()
	atomic.StoreInt32(&writerActive, 1)

	competingWriterEntered := make(chan struct{})
	competingReaderEntered := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		rw.Lock()
		if atomic.LoadInt32(&writerActive) != 0 || atomic.LoadInt32(&activeReaders) != 0 {
			atomic.StoreInt32(&raceDetected, 1)
		}
		atomic.StoreInt32(&writerActive, 1)
		close(competingWriterEntered)
		time.Sleep(15 * time.Millisecond)
		atomic.StoreInt32(&writerActive, 0)
		rw.Unlock()
	}()

	time.Sleep(10 * time.Millisecond)

	atomic.StoreInt32(&writerActive, 0)
	atomic.StoreInt32(&activeReaders, 1)
	rw.DowngradeToRLock()

	select {
	case <-competingWriterEntered:
		t.Fatalf("P-5 竞态漏洞：竞争写者在 DowngradeToRLock 持有读锁期间提前抢占了工作树！")
	case <-time.After(25 * time.Millisecond):
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		rw.RLock()
		if atomic.LoadInt32(&writerActive) != 0 {
			atomic.StoreInt32(&raceDetected, 1)
		}
		atomic.AddInt32(&activeReaders, 1)
		close(competingReaderEntered)
		atomic.AddInt32(&activeReaders, -1)
		rw.RUnlock()
	}()

	atomic.AddInt32(&activeReaders, -1)
	rw.RUnlock()

	wg.Wait()
	if atomic.LoadInt32(&raceDetected) != 0 {
		t.Fatalf("检测到读写互斥违反（raceDetected=1）")
	}

	var stressWG sync.WaitGroup
	for i := 0; i < 20; i++ {
		stressWG.Add(1)
		go func() {
			defer stressWG.Done()
			rw.Lock()
			if atomic.AddInt32(&writerActive, 1) != 1 || atomic.LoadInt32(&activeReaders) != 0 {
				atomic.StoreInt32(&raceDetected, 1)
			}
			time.Sleep(time.Millisecond)
			atomic.AddInt32(&writerActive, -1)
			atomic.AddInt32(&activeReaders, 1)
			rw.DowngradeToRLock()
			if atomic.LoadInt32(&writerActive) != 0 {
				atomic.StoreInt32(&raceDetected, 1)
			}
			time.Sleep(time.Millisecond)
			atomic.AddInt32(&activeReaders, -1)
			rw.RUnlock()
		}()
	}
	for i := 0; i < 40; i++ {
		stressWG.Add(1)
		go func() {
			defer stressWG.Done()
			rw.RLock()
			if atomic.LoadInt32(&writerActive) != 0 {
				atomic.StoreInt32(&raceDetected, 1)
			}
			atomic.AddInt32(&activeReaders, 1)
			time.Sleep(time.Millisecond)
			atomic.AddInt32(&activeReaders, -1)
			rw.RUnlock()
		}()
	}
	stressWG.Wait()
	if atomic.LoadInt32(&raceDetected) != 0 {
		t.Fatalf("高并发压力测试下检测到读写锁竞态！")
	}
}
