package main

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"time"

	"github.com/Spiritreader/avior-go/api"
	"github.com/Spiritreader/avior-go/config"
	"github.com/Spiritreader/avior-go/db"
	"github.com/Spiritreader/avior-go/globalstate"
	"github.com/Spiritreader/avior-go/redis"
	"github.com/Spiritreader/avior-go/scan"
	"github.com/Spiritreader/avior-go/tools"
	"github.com/Spiritreader/avior-go/worker"
	"github.com/kpango/glg"
	"gopkg.in/natefinch/lumberjack.v2"
)

var (
	resumeChan chan string
)

// ensureLogPermissions keeps the runtime log files world-readable/writable.
//
// umask cannot help here: lumberjack passes 0600 to os.OpenFile, and a umask only
// removes permission bits. The mode is fixed once the file exists and re-checked
// periodically so lumberjack's 10 MB rotation does not leave a 0600 file behind.
func ensureLogPermissions(logDir string) {
	fixLogPermissions(logDir)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		fixLogPermissions(logDir)
	}
}

// fixLogPermissions makes every file in the log directory world-readable and
// writable. It covers lumberjack's rotated files and logs created before this
// rule existed, not just the two the process holds open.
func fixLogPermissions(logDir string) {
	entries, err := os.ReadDir(logDir)
	if err != nil {
		_ = glg.Warnf("could not read log directory %s: %s", logDir, err)
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(logDir, entry.Name())
		if err := os.Chmod(path, 0666); err != nil {
			_ = glg.Warnf("could not chmod log file %s: %s", path, err)
		}
	}
}

func main() {
	resumeChan = make(chan string, 1)
	apiChan := make(chan string)
	serviceChan := make(chan string, 1)
	_ = globalstate.Instance()

	// Set up logger
	//log := glg.FileWriter(filepath.Join("log", "main.log"), os.ModeAppend)
	// Create the log dir explicitly with 0775: glg.FileWriter's perm argument is
	// passed BOTH to os.MkdirAll (dir) and OpenFile (file), so one value cannot be
	// right for both. A dir needs the x bit (0755), a file should be 0644. The old
	// os.ModeAppend (flag bit = 0 as permission) made the dir 000 on Linux.
	logDir := filepath.Join(globalstate.ReflectionPath(), "log")
	// MkdirAll does NOT fix permissions of an already existing directory. A legacy
	// log/ dir created with mode 000 (by the old os.ModeAppend bug) would stay
	// inaccessible forever, so chmod explicitly after creation.
	if err := os.MkdirAll(logDir, 0775); err != nil {
		_ = glg.Errorf("could not create log directory %s: %s", logDir, err)
	}
	if err := os.Chmod(logDir, 0775); err != nil {
		_ = glg.Errorf("could not fix permissions on log directory %s: %s", logDir, err)
	}
	errlog := glg.FileWriter(filepath.Join(logDir, "err.log"), 0666)
	log := &lumberjack.Logger{
		Filename: filepath.Join(globalstate.ReflectionPath(), "log", "main.log"),
		MaxSize:  10, // megabytes
		//MaxBackups: 3,
		//MaxAge:     28,   //days
		//Compress:   false, // disabled by default
	}

	glg.Get().
		SetMode(glg.BOTH).
		SetTimeLocation(time.Local).
		//AddLevelWriter(glg.LOG, log).
		AddLevelWriter(glg.INFO, log).
		AddLevelWriter(glg.WARN, log).
		AddLevelWriter(glg.DEBG, log).
		AddLevelWriter(glg.FATAL, errlog).
		AddLevelWriter(glg.ERR, errlog).
		AddLevelWriter(glg.FAIL, errlog).
		SetLevelColor(glg.ERR, glg.Red).
		SetLevelColor(glg.DEBG, glg.Cyan)
	_ = glg.Info("version ==>", "hey (2.0.1) codename odysseus")
	defer log.Close()

	// Runtime logs must be readable/writable for every authorized user on the host.
	// lumberjack opens its file with 0600 and rotates it, and logs written before a
	// fix stay 0600, so the whole directory is corrected here and re-checked
	// periodically.
	go ensureLogPermissions(logDir)

	// read cli args
	if len(os.Args) > 1 {
		arg := os.Args[1]
		if arg == "pause" {
			globalstate.Instance().Paused = true
		}
	}

	// Instantiate and load config file
	_ = config.Instance()
	if err := config.LoadLocal(); err != nil {
		copyErr := config.TryMakeCopy()
		if copyErr != nil {
			_ = glg.Errorf("error making copy of exisiting invalid config file, it may be lost, %s", copyErr)
		}
		_ = config.Save()
		_ = glg.Error("config file could not be loaded\nif this is the first startup, a new one has been created for you.\nPlease set the database url and restart the application")
		glg.Fatalf("Shutting down: %s", err)
	}

	// connect to database
	aviorDb, errConnect := db.Connect()
	defer func() {
		if errConnect == nil {
			if err := aviorDb.Client().Disconnect(context.TODO()); err != nil {
				_ = glg.Errorf("error disconnecting client, %s", err)
			}
		}
	}()
	if errConnect != nil {
		_ = glg.Errorf("error connecting to database, %s", errConnect)
		return
	}

	// Exit strategy
	ctx := context.Background()
	// trap Ctrl+C and call cancel on the context
	ctx, cancel := context.WithCancel(ctx)
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	defer func() {
		signal.Stop(c)
		cancel()
	}()

	go func() {
		select {
		case <-c:
			_ = glg.Info("interrupt signal received, finishing all operations, please stand by")
			select {
			case serviceChan <- "stop":
				_ = glg.Info("stop signal sent to channel")
			default:
			}
			globalstate.SendWake()
			cancel()
		case <-ctx.Done():
		}
	}()

	// Run service
	wg := new(sync.WaitGroup)
	defer wg.Wait()
	wg.Add(2)
	go runService(ctx, wg, cancel, apiChan, serviceChan)
	go api.Run(serviceChan, wg, apiChan, aviorDb)
}

// runService runs the main service loop
//
// Params:
//
// ctx is the cancel context that is used to catch ctrl+c
//
// wg is the WaitGroup that is used to keep the main function waiting until
// the service exits
func runService(ctx context.Context, wg *sync.WaitGroup, cancel context.CancelFunc, apiChan chan string, serviceChan chan string) {
	state := globalstate.Instance()
	var sleepTime int
	refreshConfig()
	dataStore := db.Get()
	sleepTime = 5

	// initial client retrieval must succeed
	client, err := dataStore.GetClientForMachine()
	if err != nil {
		_ = glg.Errorf("could not retrieve client data for machine, shutting down service")
		wg.Done()
		apiChan <- "stop"
		cancel()
		return
	}

	// sign in current machine and start loop
	err = dataStore.SignInClient(client)
	if err != nil {
		_ = glg.Info("signed in %s", client.Name)
	}

	// directory scanner: runs the definitions bound to this instance
	scan.Init(dataStore, client)
	go scan.Default.StartScheduler(ctx)

MainLoop:
	for {
		// check if client is allowed to run
		canRun := tools.InTimeSpan(client.AvailabilityStart, client.AvailabilityEnd, time.Now())
		if !canRun && !state.Sleeping {
			_ = glg.Infof("client %s moving to standby, active hours: %s - %s",
				client.Name, client.AvailabilityStart, client.AvailabilityEnd)
			state.Sleeping = true
			sleepTime = 5
		} else if canRun && state.Sleeping {
			_ = glg.Infof("client %s resuming, active hours: %s - %s",
				client.Name, client.AvailabilityStart, client.AvailabilityEnd)
			state.Sleeping = false
			sleepTime = 1
		}

		if !state.Sleeping && !state.Paused && !state.ShutdownPending {

			refreshConfig()
			job, err := dataStore.GetNextJobForClient(client)
			if err != nil {
				_ = glg.Errorf("failed getting next job: %s", err)
			} else if job != nil {
				_, err = dataStore.DeleteJob(job.ID.Hex())
				worker.ProcessJob(dataStore, client, job, resumeChan)
				if err != nil {
					_ = glg.Failf("couldn't delete job, program has to pause to prevent it from retaking the job")
					state.Paused = true
				}
			}
		}

		// skip sleep when more jobs are queued, also serves as exit point
		select {
		case msg := <-serviceChan:
			if msg == "stop" {
				_ = glg.Info("service stop signal received")
				break MainLoop
			}
		default:
		}
		select {
		case <-resumeChan:
			continue
		default:
		}

		select {
		case <-globalstate.WakeChan():
		case <-time.After(time.Duration(sleepTime) * time.Minute):
		}

		// refresh client after sleeping time to ensure settings are updated properly
		newClient, err := dataStore.GetClientForMachine()
		if err != nil {
			_ = glg.Warnf("could not refresh client %s, using cached data", client.Name)
		} else {
			client = newClient
		}

	}
	_ = dataStore.SignOutThisClient()
	apiChan <- "stop"
	redis := redis.Get()
	redis.Handle.Close()
	wg.Done()
	cancel()
}

func refreshConfig() {
	cfg := config.Instance()
	prevRedisCfg := cfg.Local.Redis
	err := config.LoadLocal()
	if err != nil {
		_ = glg.Warnf("could not refresh config: %s", err)
		time.Sleep(1 * time.Second)
		_ = glg.Warnf("retry config load")
		err = config.LoadLocal()
		if err != nil {
			_ = glg.Errorf("could not refresh config: %s", err)
			return
		}
	}
	err = db.Get().LoadSharedConfig()
	if err != nil {
		_ = glg.Infof("could not refresh shared config from db: %s", err)
	}
	redis.AutoManage(prevRedisCfg)
}
