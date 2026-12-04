import express, { type Request, type Response } from "express";
import path from "path";
import { getIO } from "../websocket.js";
import { getDirname } from "../../utils/pollyfills.js";
import { authorizeDimafxOverlay } from '../services/dimafx-overlay.service.js';

const router = express.Router();
const __dirname = getDirname(import.meta.url);

router.get('/overlays/dimafx-player.js', (_req, res) => {
    res.setHeader('Cache-Control', 'no-store');
    res.sendFile(path.join(__dirname, 'public', 'dimafx-player.js'));
});

// Copy chooser shared by trigger.html and dimafx-player.js (MEDIA_OPTIMIZE.md → Players).
router.get('/overlays/media-sources.js', (_req, res) => {
    res.setHeader('Cache-Control', 'no-store');
    res.sendFile(path.join(__dirname, 'public', 'media-sources.js'));
});

router.get('/overlays/dimafx/:channelID', (req, res) => {
    res.setHeader('Cache-Control', 'no-store');
    res.setHeader('Referrer-Policy', 'no-referrer');
    if (!authorizeDimafxOverlay(String(req.params.channelID), req.query.token)) {
        res.status(403).send('Invalid DimaFX overlay link');
        return;
    }
    res.sendFile(path.join(__dirname, 'public', 'dimafx.html'));
});

    // GET /overlays/triggers/:channelID - Serve trigger.html
router.get('/overlays/triggers/:channelID', async (req: Request, res: Response) => {
        try {
            res.sendFile(path.join(__dirname, 'public', 'trigger.html'));
        } catch (error) {
            console.error('Error serving trigger overlay:', {
                channelID: req.params.channelID,
                error: error instanceof Error ? error.message : String(error),
                timestamp: new Date().toISOString()
            });

            res.status(500).json({
                error: true,
                message: 'Error loading trigger overlay',
                status: 500
            });
        }
    });

    // GET /overlays/furry/:channelID - Serve furry.html
router.get('/overlays/furry/:channelID', async (req: Request, res: Response) => {
        try {
            res.sendFile(path.join(__dirname, 'public', 'furry.html'));
        } catch (error) {
            console.error('Error serving furry overlay:', {
                channelID: req.params.channelID,
                error: error instanceof Error ? error.message : String(error),
                timestamp: new Date().toISOString()
            });

            res.status(500).json({
                error: true,
                message: 'Error loading furry overlay',
                status: 500
            });
        }
    });

    // POST /overlays/furry/:channelID - Emit furry event via websocket
router.post('/overlays/furry/:channelID', async (req: Request, res: Response) => {
        try {
            const { channelID } = req.params;
            const { username, value } = req.body;

            if (!username || !value) {
                return res.status(400).json({
                    error: true,
                    message: 'Username and value are required',
                    status: 400
                });
            }

            const io = getIO();

            if (!io) {
                return res.status(500).json({
                    error: true,
                    message: 'Websocket not initialized',
                    status: 500
                });
            }

            io.of(`/overlays/furry/${channelID}`).emit('furry', { username, value });

            res.status(200).json({ message: 'Furry event triggered' });
        } catch (error) {
            console.error('Error triggering furry event:', {
                channelID: req.params.channelID,
                body: req.body,
                error: error instanceof Error ? error.message : String(error),
                timestamp: new Date().toISOString()
            });

            res.status(500).json({
                error: true,
                message: 'Internal server error',
                status: 500
            });
        }
    });

export const overlayRoute = router;
